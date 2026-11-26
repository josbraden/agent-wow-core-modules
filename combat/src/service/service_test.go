package service

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	combatv1 "agentwow-core/combat/src/api/combatv1"
	kitv1 "agentwow-core/combat/src/api/kitv1"
	movementv1 "agentwow-core/combat/src/api/movementv1"
	worldv1 "agentwow-core/combat/src/api/worldv1"
	"agentwow-core/combat/src/kit"
	"agentwow-core/combat/src/kittest"
	"agentwow-core/combat/src/wow"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	me     = uint64(42)
	kobold = uint64(0xF130000006000101)
)

// sim stands in for the world and movement modules.
type sim struct {
	mu                  sync.Mutex
	pos                 wow.Vec3
	o                   float32
	epoch               uint32
	target              *worldv1.Entity
	self                *worldv1.Self
	moves, faces, stops int
}

func setup(t *testing.T) (*Service, *kit.FakeSession, *sim) {
	t.Helper()
	poll = 20 * time.Millisecond
	fake := kit.NewFakeSession()
	sm := &sim{pos: wow.Vec3{X: 100, Y: 100, Z: 10}, self: &worldv1.Self{Guid: me, Health: 100, MaxHealth: 100}}
	handle := func(module, method string, fn func(*anypb.Any) proto.Message) {
		fake.Handle(module, method, func(_ context.Context, a *anypb.Any) (proto.Message, error) {
			sm.mu.Lock()
			defer sm.mu.Unlock()
			if m := fn(a); m != nil {
				return m, nil
			}
			return nil, status.Error(codes.NotFound, "object is not visible")
		})
	}
	handle("world", "object", func(a *anypb.Any) proto.Message {
		var req worldv1.ObjectRequest
		a.UnmarshalTo(&req)
		if sm.target == nil || sm.target.Guid != req.Guid {
			return nil
		}
		e := proto.Clone(sm.target).(*worldv1.Entity)
		e.Distance = sm.pos.Dist(wow.Vec3{X: e.X, Y: e.Y, Z: e.Z})
		return e
	})
	handle("world", "self", func(*anypb.Any) proto.Message {
		s := proto.Clone(sm.self).(*worldv1.Self)
		s.X, s.Y, s.Z, s.Orientation = sm.pos.X, sm.pos.Y, sm.pos.Z, sm.o
		return s
	})
	handle("movement", "move_to", func(a *anypb.Any) proto.Message {
		var req movementv1.MoveRequest
		a.UnmarshalTo(&req)
		sm.moves++
		dest := wow.Vec3{X: req.X, Y: req.Y, Z: req.Z}
		if d := sm.pos.Dist2D(dest); d > req.Within {
			sm.pos = sm.pos.Toward(dest, d-req.Within)
		}
		return &kitv1.Job{Id: "move-" + strconv.Itoa(sm.moves), State: kit.StateRunning}
	})
	handle("movement", "wait", func(*anypb.Any) proto.Message { return &kitv1.Job{State: kit.StateSucceeded} })
	handle("movement", "face", func(a *anypb.Any) proto.Message {
		var req movementv1.FaceRequest
		a.UnmarshalTo(&req)
		sm.faces++
		sm.o = sm.pos.Angle(wow.Vec3{X: req.GetPoint().GetX(), Y: req.GetPoint().GetY()})
		return &movementv1.MovementState{Ready: true}
	})
	handle("movement", "stop", func(*anypb.Any) proto.Message { sm.stops++; return &movementv1.MovementState{Ready: true} })
	handle("movement", "state", func(*anypb.Any) proto.Message {
		return &movementv1.MovementState{Ready: true, Phase: "idle", X: sm.pos.X, Y: sm.pos.Y, Z: sm.pos.Z, Epoch: sm.epoch}
	})
	s := New(t.Context(), fake, me)
	t.Cleanup(s.Close)
	return s, fake, sm
}

func feed(t *testing.T, s *Service, op uint32, payload []byte) {
	t.Helper()
	if _, err := s.OnPacket(t.Context(), &modv1.WorldPacket{Opcode: op, Payload: payload}); err != nil {
		t.Fatalf("OnPacket(%s): %v", wow.OpName(op), err)
	}
}

func build(f func(*wow.Writer)) []byte {
	w := wow.NewWriter(64)
	f(w)
	return w.Bytes()
}

func initialSpells(ids ...uint32) []byte {
	return build(func(w *wow.Writer) {
		w.U8(0)
		w.U16(uint16(len(ids)))
		for _, id := range ids {
			w.U32(id)
			w.U16(0)
		}
		w.U16(0)
	})
}

func spellEvent(count uint8, spell, t uint32) []byte {
	return build(func(w *wow.Writer) {
		w.PackedGUID(me)
		w.PackedGUID(me)
		w.U8(count)
		w.U32(spell)
		w.U32(0)
		w.U32(t)
	})
}

func castFailed(count uint8, spell uint32, code uint8) []byte {
	return build(func(w *wow.Writer) { w.U8(count); w.U32(spell); w.U8(code) })
}

func readCast(t *testing.T, p kit.SentPacket) (count uint8, spell, mask uint32, target uint64) {
	t.Helper()
	r := wow.NewReader(p.Payload)
	count, spell = r.U8(), r.U32()
	r.U8()
	if mask = r.U32(); mask&(targetUnit|targetGameObject) != 0 {
		target = r.PackedGUID()
	}
	if r.Err() != nil || r.Len() != 0 {
		t.Fatalf("CMSG_CAST_SPELL layout: %v, %d trailing bytes", r.Err(), r.Len())
	}
	return count, spell, mask, target
}

func await(t *testing.T, fake *kit.FakeSession, op uint32) kit.SentPacket {
	t.Helper()
	p, ok := fake.Await(op, 3*time.Second)
	if !ok {
		t.Fatalf("%s was not sent", wow.OpName(op))
	}
	return p
}

func waitJob(t *testing.T, s *Service, id string) *kitv1.Job {
	t.Helper()
	j, err := s.Wait(t.Context(), &kitv1.WaitRequest{Id: id, TimeoutMs: 8000})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func hasEvent(t *testing.T, s *Service, typ, text string) bool {
	t.Helper()
	r, _ := s.Events(t.Context(), &kitv1.EventsRequest{Limit: 200})
	for _, e := range r.Events {
		if e.Type == typ && strings.Contains(e.Text, text) {
			return true
		}
	}
	return false
}

func TestManifest(t *testing.T) {
	kittest.CheckManifest(t, kittest.Module{Dir: "../..", Name: "combat", Requires: []string{"movement", "world"}, File: combatv1.File_combat_proto,
		RPC: map[string]string{
			"status": combatv1.Combat_GetStatus_FullMethodName, "spells": combatv1.Combat_ListSpells_FullMethodName,
			"cast": combatv1.Combat_Cast_FullMethodName, "target": combatv1.Combat_SetTarget_FullMethodName,
			"attack": combatv1.Combat_Attack_FullMethodName, "stop_attack": combatv1.Combat_StopAttack_FullMethodName,
			"engage": combatv1.Combat_Engage_FullMethodName, "revive": combatv1.Combat_Revive_FullMethodName,
			"job": combatv1.Combat_GetJob_FullMethodName, "wait": combatv1.Combat_Wait_FullMethodName,
			"cancel": combatv1.Combat_Cancel_FullMethodName, "events": combatv1.Combat_Events_FullMethodName,
		},
		Packet: combatv1.Combat_OnPacket_FullMethodName, BeforeLogout: combatv1.Combat_BeforeLogout_FullMethodName})
}

func TestEngageApproachesAttacksAndCasts(t *testing.T) {
	s, fake, sm := setup(t)
	feed(t, s, wow.SMSG_INITIAL_SPELLS, initialSpells(78, 284, 6673))
	sm.mu.Lock()
	sm.target = &worldv1.Entity{Guid: kobold, Name: "Kobold Vermin", X: 100, Y: 120, Z: 10, Health: 30, MaxHealth: 30,
		Reaction: "hostile", Attackable: true, CombatReach: 1.5}
	sm.mu.Unlock()
	job, err := s.Engage(t.Context(), &combatv1.EngageRequest{Guid: kobold, Rotation: []uint32{78}})
	if err != nil {
		t.Fatal(err)
	}
	if wow.NewReader(await(t, fake, wow.CMSG_ATTACKSWING).Payload).U64() != kobold {
		t.Fatal("auto-attack must target the kobold")
	}
	count, spell, mask, target := readCast(t, await(t, fake, wow.CMSG_CAST_SPELL))
	if spell != 284 || mask != targetUnit || target != kobold {
		t.Fatalf("rotation cast: spell %d mask %#x target %#x (want the highest known rank, 284)", spell, mask, target)
	}
	sm.mu.Lock()
	moves, faces, dist := sm.moves, sm.faces, sm.pos.Dist(wow.Vec3{X: 100, Y: 120, Z: 10})
	sm.mu.Unlock()
	if moves == 0 || faces == 0 || dist > 4 {
		t.Fatalf("approach: %d moves, %d faces, %.1f yards away", moves, faces, dist)
	}
	feed(t, s, wow.SMSG_ATTACKSTART, build(func(w *wow.Writer) { w.U64(me); w.U64(kobold) }))
	feed(t, s, wow.SMSG_CAST_FAILED, castFailed(count, 284, 85))
	if !hasEvent(t, s, "cast_failed", "no_power") {
		t.Fatal("cast failures must be reported with the server's reason")
	}
	feed(t, s, wow.SMSG_ATTACKERSTATEUPDATE, build(func(w *wow.Writer) { w.U32(2); w.PackedGUID(me); w.PackedGUID(kobold); w.U32(12); w.U32(0) }))
	feed(t, s, wow.SMSG_LOG_XPGAIN, build(func(w *wow.Writer) {
		w.U64(kobold)
		w.U32(45)
		w.U8(0)
		w.U32(45)
		w.F32(1)
		w.U8(0)
	}))
	sm.mu.Lock()
	sm.target.Dead, sm.target.Health = true, 0
	sm.mu.Unlock()
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded || j.Result["xp"] != "45" || !strings.Contains(j.Detail, "Kobold Vermin") {
		t.Fatalf("engage job %v", j)
	}
	if st, _ := s.GetStatus(t.Context(), &emptypb.Empty{}); st.DamageDealt != 12 || st.Kills != 1 || st.XpGained != 45 || !st.AutoAttacking {
		t.Fatalf("status %v", st)
	}
	await(t, fake, wow.CMSG_ATTACKSTOP)
}

func TestEngageRefusesBadTargets(t *testing.T) {
	s, _, sm := setup(t)
	sm.mu.Lock()
	sm.target = &worldv1.Entity{Guid: kobold, Name: "Guard", X: 102, Y: 100, Z: 10, Health: 5, MaxHealth: 5, Reaction: "friendly"}
	sm.mu.Unlock()
	job, _ := s.Engage(t.Context(), &combatv1.EngageRequest{Guid: kobold})
	if j := waitJob(t, s, job.Id); j.State != kit.StateFailed || !strings.Contains(j.Error, "friendly") {
		t.Fatalf("friendly target: %v", j)
	}
	job, _ = s.Engage(t.Context(), &combatv1.EngageRequest{Guid: 99})
	if j := waitJob(t, s, job.Id); j.State != kit.StateFailed || !strings.Contains(j.Error, "not visible") {
		t.Fatalf("missing target: %v", j)
	}
	if _, err := s.Engage(t.Context(), &combatv1.EngageRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Fatal("engage without a target must be rejected")
	}
}

func TestCastReportsServerVerdicts(t *testing.T) {
	s, fake, _ := setup(t)
	feed(t, s, wow.SMSG_INITIAL_SPELLS, initialSpells(78, 284, 6673))
	cast := func(req *combatv1.CastRequest) chan *combatv1.CastResult {
		ch := make(chan *combatv1.CastResult, 1)
		go func() {
			r, err := s.Cast(t.Context(), req)
			if err != nil {
				t.Error(err)
			}
			ch <- r
		}()
		return ch
	}
	done := cast(&combatv1.CastRequest{SpellId: 6673})
	count, spell, mask, _ := readCast(t, await(t, fake, wow.CMSG_CAST_SPELL))
	if spell != 6673 || mask != 0 {
		t.Fatalf("self cast: spell %d mask %#x", spell, mask)
	}
	feed(t, s, wow.SMSG_SPELL_START, spellEvent(count, 6673, 0))
	feed(t, s, wow.SMSG_SPELL_GO, spellEvent(count, 6673, 0))
	if r := <-done; r.GetResult() != "succeeded" {
		t.Fatalf("instant cast: %v", r)
	}
	fake.Reset()
	done = cast(&combatv1.CastRequest{SpellId: 78, Target: kobold})
	count, spell, _, target := readCast(t, await(t, fake, wow.CMSG_CAST_SPELL))
	if spell != 284 || target != kobold {
		t.Fatalf("ranked cast: spell %d target %#x", spell, target)
	}
	feed(t, s, wow.SMSG_CAST_FAILED, castFailed(count, 284, 97))
	if r := <-done; r.GetResult() != "failed" || r.GetReason() != "out_of_range" {
		t.Fatalf("failed cast: %v", r)
	}
	if _, err := s.Cast(t.Context(), &combatv1.CastRequest{SpellId: 133}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unknown spell: %v", err)
	}
	feed(t, s, wow.SMSG_LEARNED_SPELL, build(func(w *wow.Writer) { w.U32(285); w.U16(0) }))
	feed(t, s, wow.SMSG_SPELL_COOLDOWN, build(func(w *wow.Writer) { w.U64(me); w.U8(0); w.U32(6673); w.U32(5000) }))
	sp, _ := s.ListSpells(t.Context(), &emptypb.Empty{})
	ranks, cooling := false, false
	for _, x := range sp.Spells {
		ranks = ranks || (x.Id == 285 && x.FirstRank == 78 && x.Rank == 3)
		cooling = cooling || (x.Id == 6673 && x.CooldownMs > 4000)
	}
	if !ranks || !cooling {
		t.Fatalf("spell list %v", sp.Spells)
	}
}

func TestReviveRunsBackToTheCorpse(t *testing.T) {
	s, fake, sm := setup(t)
	sm.mu.Lock()
	sm.self.Dead = true
	sm.mu.Unlock()
	job, _ := s.Revive(t.Context(), &emptypb.Empty{})
	await(t, fake, wow.CMSG_REPOP_REQUEST)
	sm.mu.Lock() // the server makes a ghost and teleports it to a graveyard
	sm.self.Ghost, sm.pos = true, wow.Vec3{X: 300, Y: 300, Z: 10}
	sm.epoch++
	sm.mu.Unlock()
	feed(t, s, wow.SMSG_CORPSE_RECLAIM_DELAY, u32(0))
	await(t, fake, wow.MSG_CORPSE_QUERY)
	feed(t, s, wow.MSG_CORPSE_QUERY, build(func(w *wow.Writer) { w.U8(1); w.U32(0); w.Vec3(wow.Vec3{X: 110, Y: 100, Z: 10}); w.U32(0); w.U32(0) }))
	if wow.NewReader(await(t, fake, wow.CMSG_RECLAIM_CORPSE).Payload).U64() != me {
		t.Fatal("reclaim layout")
	}
	sm.mu.Lock()
	sm.self.Dead, sm.self.Ghost = false, false
	moves := sm.moves
	sm.mu.Unlock()
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded || moves != 1 {
		t.Fatalf("revive job %v after %d moves", j, moves)
	}
}

func TestMalformedPacketsAreContained(t *testing.T) {
	s, _, _ := setup(t)
	for _, op := range []uint32{wow.SMSG_INITIAL_SPELLS, wow.SMSG_LEARNED_SPELL, wow.SMSG_SUPERCEDED_SPELL, wow.SMSG_SPELL_COOLDOWN,
		wow.SMSG_CAST_FAILED, wow.SMSG_SPELL_START, wow.SMSG_SPELL_GO, wow.SMSG_SPELL_FAILURE, wow.SMSG_ATTACKSTART, wow.SMSG_ATTACKSTOP,
		wow.SMSG_ATTACKERSTATEUPDATE, wow.SMSG_LOG_XPGAIN, wow.SMSG_PARTYKILLLOG, wow.MSG_CORPSE_QUERY, wow.SMSG_CORPSE_RECLAIM_DELAY,
		wow.SMSG_ATTACKSWING_BADFACING} {
		for _, payload := range [][]byte{nil, {0xFF}, {1, 42, 0}} {
			if _, err := s.OnPacket(t.Context(), &modv1.WorldPacket{Opcode: op, Payload: payload}); err != nil {
				t.Fatalf("%s returned %v", wow.OpName(op), err)
			}
		}
	}
	if !hasEvent(t, s, "bad_packet", "") {
		t.Fatal("malformed packets must be logged")
	}
}
