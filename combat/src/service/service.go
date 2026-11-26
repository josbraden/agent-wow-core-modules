// Package service implements the combat module: spells, casting, auto-attack,
// fight jobs, and recovery from death.
package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"

	combatv1 "agentwow-core/combat/src/api/combatv1"
	kitv1 "agentwow-core/combat/src/api/kitv1"
	movementv1 "agentwow-core/combat/src/api/movementv1"
	worldv1 "agentwow-core/combat/src/api/worldv1"
	"agentwow-core/combat/src/kit"
	"agentwow-core/combat/src/wow"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	loopTick      = 250 * time.Millisecond
	globalCD      = 1500 * time.Millisecond
	attackerTTL   = 10 * time.Second
	defaultFight  = 2 * time.Minute
	maxFight      = 10 * time.Minute
	callTimeout   = 3 * time.Second
	reclaimRadius = 30 // yards; AzerothCore allows 39

	targetUnit       = 0x00000002
	targetDest       = 0x00000040
	targetGameObject = 0x00000800
)

// poll paces the revive job's checks; tests shorten it.
var poll = 500 * time.Millisecond

var swingErrors = map[uint32]string{
	wow.SMSG_ATTACKSWING_NOTINRANGE: "not_in_range", wow.SMSG_ATTACKSWING_BADFACING: "bad_facing",
	wow.SMSG_ATTACKSWING_DEADTARGET: "dead_target", wow.SMSG_ATTACKSWING_CANT_ATTACK: "cant_attack",
}

type outcome struct {
	result, reason string
	castTime       uint32
}

type pendingCast struct {
	spell uint32
	ch    chan outcome
	sent  time.Time
}

type corpse struct {
	found            bool
	mapID, corpseMap uint32
	pos              wow.Vec3
}

// Service is the combat module.
type Service struct {
	combatv1.UnimplementedCombatServer
	session modv1.SessionClient
	self    uint64
	jobs    *kit.Jobs
	log     *kit.Log

	mu           sync.Mutex
	spells       map[uint32]bool
	cooldowns    map[uint32]time.Time
	backoff      map[uint32]time.Time
	count        uint8
	pending      map[uint8]*pendingCast
	gcdUntil     time.Time
	casting      uint32
	castUntil    time.Time
	attacking    bool
	attackTo     uint64
	swing        string
	swingAt      time.Time
	attackers    map[uint64]time.Time
	killed       map[uint64]uint32 // victim -> xp
	dealt, taken uint64
	kills, xp    uint32
	corpse       *corpse
	reclaimAt    time.Time
}

// New starts the combat module for the character self.
func New(ctx context.Context, session modv1.SessionClient, self uint64) *Service {
	return &Service{session: session, self: self, jobs: kit.NewJobs(ctx, "combat"), log: kit.NewLog(512),
		spells: map[uint32]bool{}, cooldowns: map[uint32]time.Time{}, backoff: map[uint32]time.Time{},
		pending: map[uint8]*pendingCast{}, attackers: map[uint64]time.Time{}, killed: map[uint64]uint32{}}
}

// Close cancels any running job.
func (s *Service) Close() { s.jobs.Drain("module stopping", 2*time.Second) }

// ---- RPCs ----

func (s *Service) GetStatus(context.Context, *emptypb.Empty) (*combatv1.CombatStatus, error) {
	now := time.Now()
	s.mu.Lock()
	st := &combatv1.CombatStatus{AutoAttacking: s.attacking, DamageDealt: s.dealt, DamageTaken: s.taken,
		Kills: s.kills, XpGained: s.xp, GlobalCooldownMs: msUntil(now, s.gcdUntil)}
	if s.attacking {
		st.AttackTarget = s.attackTo
	}
	if now.Before(s.castUntil) {
		st.CastingSpell, st.CastRemainingMs = s.casting, msUntil(now, s.castUntil)
	}
	for g, at := range s.attackers {
		if now.Sub(at) < attackerTTL {
			st.Attackers = append(st.Attackers, g)
		}
	}
	s.mu.Unlock()
	sort.Slice(st.Attackers, func(i, j int) bool { return st.Attackers[i] < st.Attackers[j] })
	if j := s.jobs.Current(); j != nil {
		st.Job = j.Proto()
	}
	return st, nil
}

func (s *Service) ListSpells(context.Context, *emptypb.Empty) (*combatv1.SpellsResponse, error) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	resp := &combatv1.SpellsResponse{}
	for id := range s.spells {
		sp := &combatv1.Spell{Id: id, CooldownMs: msUntil(now, s.cooldowns[id])}
		if first, rank, ok := wow.SpellRank(id); ok {
			sp.FirstRank, sp.Rank = first, rank
		}
		resp.Spells = append(resp.Spells, sp)
	}
	sort.Slice(resp.Spells, func(i, j int) bool { return resp.Spells[i].Id < resp.Spells[j].Id })
	return resp, nil
}

func (s *Service) Cast(ctx context.Context, req *combatv1.CastRequest) (*combatv1.CastResult, error) {
	if req.GetSpellId() == 0 {
		return nil, status.Error(codes.InvalidArgument, "spell_id is required")
	}
	s.mu.Lock()
	id := s.bestLocked(req.GetSpellId())
	known := s.knownLocked(id)
	s.mu.Unlock()
	if !known {
		return nil, status.Errorf(codes.FailedPrecondition, "spell %d is not known; see combat.spells", req.GetSpellId())
	}
	ch, err := s.castSpell(ctx, id, targets(req.GetTarget(), req.GetDest()))
	if err != nil {
		return nil, kit.Safe(err)
	}
	res := &combatv1.CastResult{SpellId: id, Result: "sent"}
	timer := time.NewTimer(kit.Millis(req.GetWaitMs(), 2*time.Second, 20*time.Second))
	defer timer.Stop()
	for {
		select {
		case o := <-ch:
			res.Result, res.Reason, res.CastTimeMs = o.result, o.reason, max(res.CastTimeMs, o.castTime)
			if o.result != "casting" {
				return res, nil
			}
		case <-timer.C:
			return res, nil
		case <-ctx.Done():
			return res, nil
		}
	}
}

func (s *Service) SetTarget(ctx context.Context, req *combatv1.TargetRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, kit.Safe(s.send(ctx, wow.CMSG_SET_SELECTION, u64(req.GetGuid())))
}

func (s *Service) Attack(ctx context.Context, req *combatv1.TargetRequest) (*emptypb.Empty, error) {
	if req.GetGuid() == 0 {
		return nil, status.Error(codes.InvalidArgument, "guid is required")
	}
	if err := s.send(ctx, wow.CMSG_SET_SELECTION, u64(req.GetGuid())); err != nil {
		return nil, kit.Safe(err)
	}
	return &emptypb.Empty{}, kit.Safe(s.send(ctx, wow.CMSG_ATTACKSWING, u64(req.GetGuid())))
}

func (s *Service) StopAttack(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
	s.jobs.CancelCurrent("stopped attacking")
	return &emptypb.Empty{}, kit.Safe(s.send(ctx, wow.CMSG_ATTACKSTOP, nil))
}

func (s *Service) Engage(_ context.Context, req *combatv1.EngageRequest) (*kitv1.Job, error) {
	switch {
	case req.GetGuid() == 0:
		return nil, status.Error(codes.InvalidArgument, "guid is required")
	case len(req.GetRotation()) > 16:
		return nil, status.Error(codes.InvalidArgument, "at most 16 rotation spells")
	case req.GetRange() < 0 || req.GetRange() > 45:
		return nil, status.Error(codes.InvalidArgument, "range must be 0-45 yards")
	}
	auto := req.GetRange() <= 8
	if req.AutoAttack != nil {
		auto = req.GetAutoAttack()
	}
	timeout := kit.Millis(req.GetTimeoutMs(), defaultFight, maxFight)
	rotation := append([]uint32(nil), req.GetRotation()...)
	job := s.jobs.Start("engage", func(ctx context.Context, job *kit.Job) error {
		return s.fight(ctx, job, req.GetGuid(), rotation, req.GetRange(), auto, timeout)
	})
	return job.Proto(), nil
}

func (s *Service) Revive(context.Context, *emptypb.Empty) (*kitv1.Job, error) {
	return s.jobs.Start("revive", s.revive).Proto(), nil
}

func (s *Service) GetJob(_ context.Context, req *kitv1.JobRequest) (*kitv1.Job, error) {
	return s.jobs.GetRPC(req)
}

func (s *Service) Wait(ctx context.Context, req *kitv1.WaitRequest) (*kitv1.Job, error) {
	return s.jobs.WaitRPC(ctx, req)
}

func (s *Service) Cancel(ctx context.Context, req *kitv1.JobRequest) (*kitv1.Job, error) {
	return s.jobs.CancelRPC(ctx, req)
}

func (s *Service) Events(_ context.Context, req *kitv1.EventsRequest) (*kitv1.EventsResponse, error) {
	return s.log.EventsRPC(req), nil
}

func (s *Service) BeforeLogout(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
	s.jobs.CancelCurrent("logging out")
	s.mu.Lock()
	attacking := s.attacking
	s.mu.Unlock()
	if attacking {
		s.send(ctx, wow.CMSG_ATTACKSTOP, nil)
	}
	return &emptypb.Empty{}, nil
}

// OnPacket never fails: agent-wow ends the session when a packet handler errors.
func (s *Service) OnPacket(_ context.Context, p *modv1.WorldPacket) (out *emptypb.Empty, _ error) {
	out = &emptypb.Empty{}
	defer kit.Recover(s.log, "packet "+wow.OpName(p.GetOpcode()))
	if err := s.handle(p.GetOpcode(), p.GetPayload()); err != nil {
		s.log.Add("bad_packet", fmt.Sprintf("%s: %v", wow.OpName(p.GetOpcode()), err))
	}
	return out, nil
}

// ---- fighting ----

// fight approaches the target, faces it, keeps auto-attack running, and casts
// the rotation until the target dies, the character dies, or time runs out.
func (s *Service) fight(ctx context.Context, job *kit.Job, target uint64, rotation []uint32, rng float32, auto bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	s.send(ctx, wow.CMSG_STANDSTATECHANGE, u32(0))
	s.send(ctx, wow.CMSG_SET_SELECTION, u64(target))
	var (
		seen, approaching     bool
		name                  string
		dest                  wow.Vec3
		movedAt, faced, swung time.Time
		failures              int
		blockedSince          time.Time
	)
	defer func() {
		bg := context.WithoutCancel(ctx)
		if approaching {
			s.call(bg, "movement", "stop", &emptypb.Empty{}, &movementv1.MovementState{})
		}
		if auto && s.attackingTarget(target) {
			s.send(bg, wow.CMSG_ATTACKSTOP, nil)
		}
	}()
	tick := time.NewTicker(loopTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s still alive after %s", orName(name, "target"), timeout)
		}
		var e worldv1.Entity
		err := s.call(ctx, "world", "object", &worldv1.ObjectRequest{Guid: target}, &e)
		switch {
		case status.Code(err) == codes.NotFound:
			if s.wasKilled(target) {
				return s.won(job, target, name)
			}
			if seen {
				return fmt.Errorf("%s left visibility", orName(name, "target"))
			}
			return errors.New("target is not visible")
		case err != nil:
			if failures++; failures > 20 {
				return fmt.Errorf("world module not answering: %v", err)
			}
			continue
		}
		failures, seen, name = 0, true, e.GetName()
		if e.GetDead() {
			return s.won(job, target, name)
		}
		switch {
		case e.GetReaction() == "friendly":
			return fmt.Errorf("%s is friendly", orName(name, "target"))
		case e.GetTappedByOther() && !e.GetTargetingMe():
			return fmt.Errorf("%s is tapped by another player", orName(name, "target"))
		}
		var me worldv1.Self
		if err := s.call(ctx, "world", "self", &emptypb.Empty{}, &me); err == nil && me.GetDead() {
			return errors.New("the character died")
		}
		job.SetDetail("fighting %s (%d/%d hp, %.1f yd)", orName(name, "target"), e.GetHealth(), e.GetMaxHealth(), e.GetDistance())
		want := rng
		if want <= 0 {
			want = meleeReach(e.GetCombatReach()) - 1.5
			if s.consumeSwing("not_in_range") {
				want = 1.5
			}
		}
		tp := wow.Vec3{X: e.GetX(), Y: e.GetY(), Z: e.GetZ()}
		if e.GetDistance() > want+0.75 {
			if !approaching || tp.Dist2D(dest) > 1.5 || time.Since(movedAt) > 2*time.Second {
				var mj kitv1.Job
				if err := s.call(ctx, "movement", "move_to", &movementv1.MoveRequest{X: tp.X, Y: tp.Y, Z: tp.Z, Within: want}, &mj); err != nil {
					job.SetDetail("cannot approach %s: %v", orName(name, "target"), err)
				} else {
					dest, movedAt, approaching = tp, time.Now(), true
				}
			}
			continue
		}
		if approaching {
			s.call(ctx, "movement", "stop", &emptypb.Empty{}, &movementv1.MovementState{})
			approaching = false
		}
		if !e.GetAttackable() && !e.GetInCombat() {
			if blockedSince.IsZero() {
				blockedSince = time.Now()
			} else if time.Since(blockedSince) > 5*time.Second {
				return fmt.Errorf("%s cannot be attacked (evading or immune)", orName(name, "target"))
			}
		} else {
			blockedSince = time.Time{}
		}
		badFacing := s.consumeSwing("bad_facing")
		if (badFacing || angleDiff(wow.Vec3{X: me.GetX(), Y: me.GetY()}.Angle(tp), me.GetOrientation()) > 0.35) && time.Since(faced) > 500*time.Millisecond {
			s.call(ctx, "movement", "face", &movementv1.FaceRequest{Point: &kitv1.Point{X: tp.X, Y: tp.Y, Z: tp.Z}}, &movementv1.MovementState{})
			faced = time.Now()
		}
		if auto && !s.attackingTarget(target) && time.Since(swung) > time.Second {
			s.send(ctx, wow.CMSG_SET_SELECTION, u64(target))
			s.send(ctx, wow.CMSG_ATTACKSWING, u64(target))
			swung = time.Now()
		}
		if id := s.nextSpell(rotation); id != 0 {
			s.castSpell(ctx, id, targets(target, nil))
		}
	}
}

func (s *Service) won(job *kit.Job, target uint64, name string) error {
	s.mu.Lock()
	xp := s.killed[target]
	s.mu.Unlock()
	job.SetDetail("killed %s", orName(name, "target"))
	job.SetResult("guid", strconv.FormatUint(target, 10))
	job.SetResult("name", name)
	job.SetResult("xp", u32s(xp))
	return nil
}

// revive releases the spirit, runs the ghost back to the corpse, and reclaims it.
func (s *Service) revive(ctx context.Context, job *kit.Job) error {
	var me worldv1.Self
	if err := s.call(ctx, "world", "self", &emptypb.Empty{}, &me); err != nil {
		return err
	}
	if !me.GetDead() {
		job.SetDetail("already alive")
		return nil
	}
	if !me.GetGhost() {
		var mv movementv1.MovementState
		if err := s.call(ctx, "movement", "state", &emptypb.Empty{}, &mv); err != nil {
			return err
		}
		job.SetDetail("releasing spirit")
		if err := s.send(ctx, wow.CMSG_REPOP_REQUEST, []byte{0}); err != nil {
			return err
		}
		err := s.until(ctx, time.Minute, func() (bool, error) {
			var now worldv1.Self
			var st movementv1.MovementState
			if s.call(ctx, "world", "self", &emptypb.Empty{}, &now) != nil || s.call(ctx, "movement", "state", &emptypb.Empty{}, &st) != nil {
				return false, nil
			}
			return now.GetGhost() && st.GetReady() && st.GetEpoch() != mv.GetEpoch() && st.GetPhase() != "loading", nil
		})
		if err != nil {
			return fmt.Errorf("releasing spirit: %w", err)
		}
	}
	job.SetDetail("locating corpse")
	s.mu.Lock()
	s.corpse = nil
	s.mu.Unlock()
	if err := s.send(ctx, wow.MSG_CORPSE_QUERY, nil); err != nil {
		return err
	}
	var c *corpse
	if err := s.until(ctx, 10*time.Second, func() (bool, error) {
		s.mu.Lock()
		c = s.corpse
		s.mu.Unlock()
		return c != nil, nil
	}); err != nil {
		return errors.New("the server did not report a corpse location")
	}
	if !c.found {
		return errors.New("no corpse to reclaim; resurrect at a spirit healer instead")
	}
	var mv movementv1.MovementState
	if err := s.call(ctx, "movement", "state", &emptypb.Empty{}, &mv); err != nil {
		return err
	}
	if mv.GetMap() != c.mapID {
		return fmt.Errorf("the corpse is reached from map %d at %.1f, %.1f, %.1f but the ghost is on map %d", c.mapID, c.pos.X, c.pos.Y, c.pos.Z, mv.GetMap())
	}
	job.SetDetail("running to the corpse at %.1f, %.1f, %.1f", c.pos.X, c.pos.Y, c.pos.Z)
	var mj kitv1.Job
	if err := s.call(ctx, "movement", "move_to", &movementv1.MoveRequest{X: c.pos.X, Y: c.pos.Y, Z: c.pos.Z, Within: 5}, &mj); err != nil {
		return fmt.Errorf("moving to the corpse: %w", err)
	}
	for mj.GetState() == kit.StateRunning {
		if err := s.call(ctx, "movement", "wait", &kitv1.WaitRequest{Id: mj.GetId(), TimeoutMs: 2000}, &mj); err != nil {
			return fmt.Errorf("moving to the corpse: %w", err)
		}
	}
	if err := s.call(ctx, "movement", "state", &emptypb.Empty{}, &mv); err != nil {
		return err
	}
	if d := (wow.Vec3{X: mv.GetX(), Y: mv.GetY(), Z: mv.GetZ()}).Dist2D(c.pos); d > reclaimRadius {
		return fmt.Errorf("stopped %.0f yards from the corpse (%s); give the ghost a path with movement.move_to", d, mj.GetError())
	}
	if c.corpseMap != c.mapID {
		job.SetDetail("at the dungeon entrance; enter it to resurrect")
		job.SetResult("at_entrance", "true")
		return nil
	}
	s.mu.Lock()
	wait := time.Until(s.reclaimAt)
	s.mu.Unlock()
	if wait > 0 {
		job.SetDetail("waiting %s before reclaiming the corpse", wait.Round(time.Second))
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(wait):
		}
	}
	for range 3 {
		if err := s.send(ctx, wow.CMSG_RECLAIM_CORPSE, u64(s.self)); err != nil {
			return err
		}
		err := s.until(ctx, 5*time.Second, func() (bool, error) {
			var now worldv1.Self
			return s.call(ctx, "world", "self", &emptypb.Empty{}, &now) == nil && !now.GetDead(), nil
		})
		if err == nil {
			job.SetDetail("resurrected at the corpse")
			return nil
		}
	}
	return errors.New("the server did not resurrect the character")
}

// ---- packets ----

func (s *Service) handle(op uint32, b []byte) error {
	r := wow.NewReader(b)
	now := time.Now()
	switch op {
	case wow.SMSG_INITIAL_SPELLS:
		r.U8()
		ids := make([]uint32, 0, 64)
		for n := int(r.U16()); n > 0 && r.Err() == nil; n-- {
			ids = append(ids, r.U32())
			r.U16()
		}
		cool := map[uint32]uint32{}
		for n := int(r.U16()); n > 0 && r.Err() == nil; n-- {
			id := r.U32()
			r.Skip(4) // item, category
			a, c := r.U32(), r.U32()
			cool[id] = max(a, c)
		}
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		clear(s.spells)
		for _, id := range ids {
			s.spells[id] = true
		}
		for id, ms := range cool {
			s.cooldowns[id] = now.Add(millis(ms))
		}
		s.mu.Unlock()
		s.log.Add("spells_loaded", fmt.Sprintf("%d spells known", len(ids)))
	case wow.SMSG_LEARNED_SPELL, wow.SMSG_REMOVED_SPELL:
		id := r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if op == wow.SMSG_LEARNED_SPELL {
			s.spells[id] = true
		} else {
			delete(s.spells, id)
		}
		s.mu.Unlock()
		if op == wow.SMSG_LEARNED_SPELL {
			s.log.Add("spell_learned", fmt.Sprintf("learned spell %d", id), "spell", u32s(id))
		}
	case wow.SMSG_SUPERCEDED_SPELL:
		old, cur := r.U32(), r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		if _, ro, ok := wow.SpellRank(old); ok { // keep the higher rank whatever the field order
			if _, rc, ok := wow.SpellRank(cur); ok && ro > rc {
				old, cur = cur, old
			}
		}
		s.mu.Lock()
		delete(s.spells, old)
		s.spells[cur] = true
		s.mu.Unlock()
	case wow.SMSG_SPELL_COOLDOWN:
		r.Skip(9) // caster GUID, flags
		s.mu.Lock()
		for r.Len() >= 8 {
			id, ms := r.U32(), r.U32()
			s.cooldowns[id] = now.Add(millis(ms))
		}
		s.mu.Unlock()
	case wow.SMSG_CAST_FAILED:
		count, spell, code := r.U8(), r.U32(), r.U8()
		if err := r.Err(); err != nil {
			return err
		}
		reason := wow.SpellResultName(code)
		p := s.takePending(count, spell, true)
		s.mu.Lock()
		s.gcdUntil = time.Time{}
		s.backoff[spell] = now.Add(backoffFor(reason))
		s.mu.Unlock()
		if p != nil {
			deliver(p.ch, outcome{result: "failed", reason: reason})
		}
		s.log.Add("cast_failed", fmt.Sprintf("spell %d failed: %s", spell, reason), "spell", u32s(spell), "reason", reason)
	case wow.SMSG_SPELL_START, wow.SMSG_SPELL_GO:
		r.PackedGUID() // item or caster
		caster := r.PackedGUID()
		count, spell := r.U8(), r.U32()
		r.U32() // cast flags
		t := r.U32()
		if err := r.Err(); err != nil || caster != s.self || s.self == 0 {
			return err
		}
		start := op == wow.SMSG_SPELL_START
		p := s.takePending(count, spell, !start)
		s.mu.Lock()
		switch {
		case start && t > 0:
			s.casting, s.castUntil = spell, now.Add(millis(t))
		case !start && s.casting == spell:
			s.casting, s.castUntil = 0, time.Time{}
		}
		s.mu.Unlock()
		if p != nil {
			if start {
				deliver(p.ch, outcome{result: "casting", castTime: t})
			} else {
				deliver(p.ch, outcome{result: "succeeded"})
			}
		}
	case wow.SMSG_SPELL_FAILURE:
		caster := r.PackedGUID()
		count, spell, code := r.U8(), r.U32(), r.U8()
		if err := r.Err(); err != nil || caster != s.self {
			return err
		}
		reason := wow.SpellResultName(code)
		p := s.takePending(count, spell, true)
		s.mu.Lock()
		if s.casting == spell {
			s.casting, s.castUntil = 0, time.Time{}
		}
		s.mu.Unlock()
		if p != nil {
			deliver(p.ch, outcome{result: "interrupted", reason: reason})
		}
		s.log.Add("cast_interrupted", fmt.Sprintf("spell %d interrupted: %s", spell, reason), "spell", u32s(spell), "reason", reason)
	case wow.SMSG_ATTACKSTART:
		attacker, victim := r.U64(), r.U64()
		if err := r.Err(); err != nil {
			return err
		}
		fresh := false
		s.mu.Lock()
		if attacker == s.self {
			s.attacking, s.attackTo = true, victim
		}
		if victim == s.self && attacker != s.self {
			last, ok := s.attackers[attacker]
			fresh = !ok || now.Sub(last) > attackerTTL
			s.attackers[attacker] = now
		}
		s.mu.Unlock()
		if fresh {
			s.log.Add("attacked", "attacked by "+guidStr(attacker), "guid", guidStr(attacker))
		}
	case wow.SMSG_ATTACKSTOP:
		attacker := r.PackedGUID()
		if err := r.Err(); err != nil {
			return err
		}
		if attacker == s.self {
			s.mu.Lock()
			s.attacking = false
			s.mu.Unlock()
		}
	case wow.SMSG_ATTACKERSTATEUPDATE:
		r.U32() // hit info
		attacker, victim, dmg := r.PackedGUID(), r.PackedGUID(), r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if attacker == s.self {
			s.dealt += uint64(dmg)
		}
		if victim == s.self && attacker != s.self {
			s.taken += uint64(dmg)
			s.attackers[attacker] = now
		}
		s.mu.Unlock()
	case wow.SMSG_LOG_XPGAIN:
		victim, xp, kind := r.U64(), r.U32(), r.U8()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.xp += xp
		if kind == 0 && victim != 0 {
			s.recordKillLocked(victim, xp)
		}
		s.mu.Unlock()
		if kind == 0 && victim != 0 {
			s.log.Add("kill", fmt.Sprintf("killed %s for %d xp", guidStr(victim), xp), "guid", guidStr(victim), "xp", u32s(xp))
		}
	case wow.SMSG_PARTYKILLLOG:
		killer, victim := r.U64(), r.U64()
		if err := r.Err(); err != nil {
			return err
		}
		if killer == s.self {
			s.mu.Lock()
			s.recordKillLocked(victim, 0)
			s.mu.Unlock()
		}
	case wow.MSG_CORPSE_QUERY:
		c := &corpse{found: r.U8() != 0}
		if c.found {
			c.mapID, c.pos, c.corpseMap = r.U32(), r.Vec3(), r.U32()
		}
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.corpse = c
		s.mu.Unlock()
	case wow.SMSG_CORPSE_RECLAIM_DELAY:
		d := r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.reclaimAt = now.Add(millis(d))
		s.mu.Unlock()
	default:
		if kind, ok := swingErrors[op]; ok {
			s.mu.Lock()
			s.swing, s.swingAt = kind, now
			if kind == "dead_target" || kind == "cant_attack" {
				s.attacking = false
			}
			s.mu.Unlock()
		}
	}
	return r.Err()
}

// ---- helpers ----

func (s *Service) castSpell(ctx context.Context, spell uint32, tgt []byte) (chan outcome, error) {
	now := time.Now()
	ch := make(chan outcome, 4)
	s.mu.Lock()
	for c, p := range s.pending {
		if now.Sub(p.sent) > 30*time.Second {
			delete(s.pending, c)
		}
	}
	if s.count++; s.count == 0 {
		s.count = 1
	}
	count := s.count
	s.pending[count] = &pendingCast{spell: spell, ch: ch, sent: now}
	s.gcdUntil = now.Add(globalCD)
	s.mu.Unlock()
	w := wow.NewWriter(32)
	w.U8(count)
	w.U32(spell)
	w.U8(0)
	w.Raw(tgt)
	if err := s.send(ctx, wow.CMSG_CAST_SPELL, w.Bytes()); err != nil {
		s.mu.Lock()
		delete(s.pending, count)
		s.gcdUntil = time.Time{}
		s.mu.Unlock()
		return nil, err
	}
	return ch, nil
}

func (s *Service) takePending(count uint8, spell uint32, remove bool) *pendingCast {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending[count]
	if p == nil || p.spell != spell {
		return nil
	}
	if remove {
		delete(s.pending, count)
	}
	return p
}

// nextSpell returns the first rotation spell that is known and ready.
func (s *Service) nextSpell(rotation []uint32) uint32 {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.gcdUntil) || now.Before(s.castUntil) {
		return 0
	}
	for _, id := range rotation {
		id = s.bestLocked(id)
		if s.knownLocked(id) && !now.Before(s.cooldowns[id]) && !now.Before(s.backoff[id]) {
			return id
		}
	}
	return 0
}

// bestLocked maps any rank of a spell to the highest rank the character knows.
func (s *Service) bestLocked(id uint32) uint32 {
	first, _, ok := wow.SpellRank(id)
	if !ok {
		return id
	}
	best, bestRank := id, uint32(0)
	for known := range s.spells {
		if f, r, ok := wow.SpellRank(known); ok && f == first && r > bestRank {
			best, bestRank = known, r
		}
	}
	return best
}

// knownLocked allows any spell until the server has sent the spell book.
func (s *Service) knownLocked(id uint32) bool { return len(s.spells) == 0 || s.spells[id] }

func (s *Service) recordKillLocked(victim uint64, xp uint32) {
	if len(s.killed) > 512 {
		clear(s.killed)
	}
	if _, ok := s.killed[victim]; !ok {
		s.kills++
	}
	s.killed[victim] += xp
}

func (s *Service) wasKilled(g uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.killed[g]
	return ok
}

func (s *Service) attackingTarget(g uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attacking && s.attackTo == g
}

// consumeSwing reports and clears a recent auto-attack error of one kind.
func (s *Service) consumeSwing(kind string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.swing == kind && time.Since(s.swingAt) < 2*time.Second {
		s.swing = ""
		return true
	}
	return false
}

func (s *Service) send(ctx context.Context, op uint32, payload []byte) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: op, Payload: payload})
	if err != nil {
		s.log.Add("send_failed", fmt.Sprintf("%s: %v", wow.OpName(op), err))
	}
	return err
}

func (s *Service) call(ctx context.Context, module, method string, req, resp proto.Message) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return kit.Call(ctx, s.session, module, method, req, resp)
}

// until polls cond until it holds, fails, or the timeout passes.
func (s *Service) until(ctx context.Context, timeout time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := cond()
		if ok || err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("gave up after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(poll):
		}
	}
}

func targets(target uint64, dest *kitv1.Point) []byte {
	w := wow.NewWriter(24)
	switch {
	case target != 0 && wow.Kind(target) == "gameobject":
		w.U32(targetGameObject)
		w.PackedGUID(target)
	case target != 0:
		w.U32(targetUnit)
		w.PackedGUID(target)
	case dest != nil:
		w.U32(targetDest)
		w.PackedGUID(0)
		w.Vec3(wow.Vec3{X: dest.GetX(), Y: dest.GetY(), Z: dest.GetZ()})
	default:
		w.U32(0)
	}
	return w.Bytes()
}

// meleeReach follows Unit::GetMeleeRange for a player (combat reach 1.5).
func meleeReach(targetReach float32) float32 {
	if targetReach <= 0 {
		targetReach = 1.5
	}
	return max(5, 1.5+targetReach+4.0/3.0)
}

func backoffFor(reason string) time.Duration {
	switch reason {
	case "not_ready", "no_power", "out_of_range", "unit_not_infront", "line_of_sight", "moving", "not_standing":
		return time.Second
	}
	return 5 * time.Second
}

func deliver(ch chan outcome, o outcome) {
	select {
	case ch <- o:
	default:
	}
}

func angleDiff(a, b float32) float32 {
	d := float64(wow.NormalizeAngle(a - b))
	if d > math.Pi {
		d = 2*math.Pi - d
	}
	return float32(d)
}

func msUntil(now, t time.Time) uint32 {
	if t.After(now) {
		return uint32(t.Sub(now).Milliseconds())
	}
	return 0
}

func orName(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return name
}

func millis(ms uint32) time.Duration { return time.Duration(ms) * time.Millisecond }
func u32s(v uint32) string           { return strconv.FormatUint(uint64(v), 10) }
func guidStr(g uint64) string        { return strconv.FormatUint(g, 10) }

func u32(v uint32) []byte {
	w := wow.NewWriter(4)
	w.U32(v)
	return w.Bytes()
}

func u64(v uint64) []byte {
	w := wow.NewWriter(8)
	w.U64(v)
	return w.Bytes()
}
