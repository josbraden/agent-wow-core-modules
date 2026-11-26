package service

import (
	"math"
	"strings"
	"testing"
	"time"

	kitv1 "agentwow-core/movement/src/api/kitv1"
	movementv1 "agentwow-core/movement/src/api/movementv1"
	"agentwow-core/movement/src/kit"
	"agentwow-core/movement/src/kittest"
	"agentwow-core/movement/src/wow"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

const me = uint64(42)

var start = wow.Vec3{X: 100, Y: 100, Z: 10}

func setup(t *testing.T) (*Service, *kit.FakeSession) {
	t.Helper()
	fake := kit.NewFakeSession()
	s := New(t.Context(), fake, me)
	t.Cleanup(s.Close)
	feed(t, s, wow.SMSG_LOGIN_VERIFY_WORLD, func(w *wow.Writer) { w.U32(0); w.Vec3(start); w.F32(0) })
	return s, fake
}

func feed(t *testing.T, s *Service, op uint32, build func(*wow.Writer)) {
	t.Helper()
	w := wow.NewWriter(64)
	if build != nil {
		build(w)
	}
	if _, err := s.OnPacket(t.Context(), &modv1.WorldPacket{Opcode: op, Payload: w.Bytes()}); err != nil {
		t.Fatalf("OnPacket(%s): %v", wow.OpName(op), err)
	}
}

func forced(guid uint64, counter uint32, extra func(*wow.Writer)) func(*wow.Writer) {
	return func(w *wow.Writer) {
		w.PackedGUID(guid)
		w.U32(counter)
		if extra != nil {
			extra(w)
		}
	}
}

func await(t *testing.T, fake *kit.FakeSession, op uint32) kit.SentPacket {
	t.Helper()
	p, ok := fake.Await(op, 3*time.Second)
	if !ok {
		t.Fatalf("%s was not sent", wow.OpName(op))
	}
	return p
}

// readAck decodes a client ack: packed GUID, counter, movement info, trailer.
func readAck(t *testing.T, p kit.SentPacket) (uint32, wow.MovementInfo, *wow.Reader) {
	t.Helper()
	r := wow.NewReader(p.Payload)
	if g := r.PackedGUID(); g != me {
		t.Fatalf("%s for guid %d", wow.OpName(p.Opcode), g)
	}
	counter := r.U32()
	var mi wow.MovementInfo
	mi.Read(r)
	if r.Err() != nil {
		t.Fatalf("%s: %v", wow.OpName(p.Opcode), r.Err())
	}
	return counter, mi, r
}

func readMove(t *testing.T, p kit.SentPacket) wow.MovementInfo {
	t.Helper()
	r := wow.NewReader(p.Payload)
	if g := r.PackedGUID(); g != me {
		t.Fatalf("%s for guid %d", wow.OpName(p.Opcode), g)
	}
	var mi wow.MovementInfo
	mi.Read(r)
	if r.Err() != nil || r.Len() != 0 {
		t.Fatalf("%s: err %v, %d trailing bytes", wow.OpName(p.Opcode), r.Err(), r.Len())
	}
	return mi
}

func waitJob(t *testing.T, s *Service, id string) *kitv1.Job {
	t.Helper()
	j, err := s.Wait(t.Context(), &kitv1.WaitRequest{Id: id, TimeoutMs: 5000})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func snap(t *testing.T, s *Service) *movementv1.MovementState {
	t.Helper()
	st, err := s.GetState(t.Context(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 0.05 }

func TestManifest(t *testing.T) {
	packets := kittest.CheckManifest(t, kittest.Module{Dir: "../..", Name: "movement", File: movementv1.File_movement_proto,
		RPC: map[string]string{
			"state": movementv1.Movement_GetState_FullMethodName, "move_to": movementv1.Movement_MoveTo_FullMethodName,
			"face": movementv1.Movement_Face_FullMethodName, "stop": movementv1.Movement_Stop_FullMethodName,
			"job": movementv1.Movement_GetJob_FullMethodName, "wait": movementv1.Movement_Wait_FullMethodName,
			"cancel": movementv1.Movement_Cancel_FullMethodName, "events": movementv1.Movement_Events_FullMethodName,
		},
		Packet: movementv1.Movement_OnPacket_FullMethodName, BeforeLogout: movementv1.Movement_BeforeLogout_FullMethodName})
	handled := len(speedOps) + len(flagOps) + 13
	if len(packets) != handled {
		t.Fatalf("manifest subscribes %d packets, handler covers %d", len(packets), handled)
	}
}

func TestMoveToArrivesWithClientPackets(t *testing.T) {
	s, fake := setup(t)
	feed(t, s, wow.SMSG_FORCE_RUN_SPEED_CHANGE, forced(me, 7, func(w *wow.Writer) { w.U8(0); w.F32(70) }))
	counter, _, r := readAck(t, await(t, fake, wow.CMSG_FORCE_RUN_SPEED_CHANGE_ACK))
	if speed := r.F32(); counter != 7 || speed != 70 || r.Len() != 0 {
		t.Fatalf("speed ack: counter %d speed %v", counter, speed)
	}
	job, err := s.MoveTo(t.Context(), &movementv1.MoveRequest{Path: []*kitv1.Point{{X: 110, Y: 100, Z: 10}, {X: 110, Y: 110, Z: 12}}})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded || j.Result["x"] != "110.0" {
		t.Fatalf("job %v", j)
	}
	first := readMove(t, await(t, fake, wow.MSG_MOVE_START_FORWARD))
	turn := readMove(t, await(t, fake, wow.MSG_MOVE_SET_FACING))
	stop := readMove(t, await(t, fake, wow.MSG_MOVE_STOP))
	if first.Flags != wow.MoveForward || !near(first.O, 0) || first.Pos != start {
		t.Fatalf("start %+v", first)
	}
	if turn.Flags != wow.MoveForward || !near(turn.O, math.Pi/2) {
		t.Fatalf("waypoint turn %+v", turn)
	}
	if stop.Flags != 0 || !near(stop.Pos.X, 110) || !near(stop.Pos.Y, 110) || !near(stop.Pos.Z, 12) || stop.Time < first.Time {
		t.Fatalf("stop %+v", stop)
	}
	if st := snap(t, s); st.Phase != "idle" || !near(st.Y, 110) {
		t.Fatalf("state %v", st)
	}
}

func TestNewOrderRedirectsWithoutStopping(t *testing.T) {
	s, fake := setup(t)
	first, err := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 150, Y: 100, Z: 10})
	if err != nil {
		t.Fatal(err)
	}
	await(t, fake, wow.MSG_MOVE_START_FORWARD)
	second, err := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 100, Y: 150, Z: 10, Within: 2})
	if err != nil {
		t.Fatal(err)
	}
	facing := readMove(t, await(t, fake, wow.MSG_MOVE_SET_FACING))
	if j := waitJob(t, s, first.Id); j.State != kit.StateCanceled || !strings.Contains(j.Error, "superseded") {
		t.Fatalf("first job %v", j)
	}
	if fake.Count(wow.MSG_MOVE_START_FORWARD) != 1 || fake.Count(wow.MSG_MOVE_STOP) != 0 || facing.Flags != wow.MoveForward || facing.O < math.Pi/2 || facing.O > math.Pi/2+0.3 {
		t.Fatalf("redirect sent start=%d stop=%d facing=%+v", fake.Count(wow.MSG_MOVE_START_FORWARD), fake.Count(wow.MSG_MOVE_STOP), facing)
	}
	if st := snap(t, s); st.Phase != "moving" || st.Destination.GetY() != 150 || st.Remaining <= 0 {
		t.Fatalf("moving state %v", st)
	}
	if st, _ := s.Stop(t.Context(), &emptypb.Empty{}); st.Moving {
		t.Fatal("stop must halt movement")
	}
	await(t, fake, wow.MSG_MOVE_STOP)
	if j := waitJob(t, s, second.Id); j.State != kit.StateCanceled {
		t.Fatalf("second job %v", j)
	}
}

func TestServerTeleportsAreAcknowledged(t *testing.T) {
	s, fake := setup(t)
	job, _ := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 150, Y: 100, Z: 10})
	await(t, fake, wow.MSG_MOVE_START_FORWARD)
	dest := wow.MovementInfo{Pos: wow.Vec3{X: 500, Y: 500, Z: 50}, O: 1}
	feed(t, s, wow.MSG_MOVE_TELEPORT_ACK, forced(me, 9, func(w *wow.Writer) { dest.Write(w) }))
	r := wow.NewReader(await(t, fake, wow.MSG_MOVE_TELEPORT_ACK).Payload)
	if r.PackedGUID() != me || r.U32() != 9 || r.U32() == 0 || r.Len() != 0 {
		t.Fatal("teleport ack must be packed GUID, counter, time")
	}
	if j := waitJob(t, s, job.Id); j.State != kit.StateFailed || !strings.Contains(j.Error, "teleported") {
		t.Fatalf("job after teleport %v", j)
	}
	time.Sleep(3 * tick)
	if st := snap(t, s); fake.Count(wow.MSG_MOVE_STOP) != 0 || st.X != 500 || st.Epoch != 2 {
		t.Fatalf("after teleport: stops=%d state %v", fake.Count(wow.MSG_MOVE_STOP), st)
	}
	feed(t, s, wow.SMSG_TRANSFER_PENDING, func(w *wow.Writer) { w.U32(1) })
	if _, err := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 1, Y: 1, Z: 1}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("moving during a map transfer: %v", err)
	}
	feed(t, s, wow.SMSG_NEW_WORLD, func(w *wow.Writer) { w.U32(1); w.Vec3(wow.Vec3{X: 16, Y: 16, Z: 16}); w.F32(0) })
	if p := await(t, fake, wow.MSG_MOVE_WORLDPORT_ACK); len(p.Payload) != 0 {
		t.Fatal("worldport ack has no payload")
	}
	if st := snap(t, s); st.Map != 1 || st.Phase != "idle" || st.X != 16 {
		t.Fatalf("after new world %v", st)
	}
}

func TestForcedStateChangesAreAcknowledged(t *testing.T) {
	s, fake := setup(t)
	feed(t, s, wow.SMSG_FORCE_MOVE_ROOT, forced(me, 3, nil))
	c, mi, r := readAck(t, await(t, fake, wow.CMSG_FORCE_MOVE_ROOT_ACK))
	if c != 3 || mi.Flags&wow.MoveRoot == 0 || mi.Flags&wow.MoveMaskMoving != 0 || r.Len() != 0 {
		t.Fatalf("root ack %d %+v", c, mi)
	}
	if _, err := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 110, Y: 100, Z: 10}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("rooted move: %v", err)
	}
	feed(t, s, wow.SMSG_FORCE_MOVE_UNROOT, forced(me, 4, nil))
	if c, mi, _ = readAck(t, await(t, fake, wow.CMSG_FORCE_MOVE_UNROOT_ACK)); c != 4 || mi.Flags&wow.MoveRoot != 0 {
		t.Fatalf("unroot ack %d %+v", c, mi)
	}
	feed(t, s, wow.SMSG_MOVE_WATER_WALK, forced(me, 5, nil))
	c, mi, r = readAck(t, await(t, fake, wow.CMSG_MOVE_WATER_WALK_ACK))
	if c != 5 || mi.Flags&wow.MoveWaterWalking == 0 || r.U32() != 1 || r.Len() != 0 {
		t.Fatalf("water walk ack %d %+v", c, mi)
	}
	sub := wow.NewWriter(16)
	sub.U16(uint16(wow.SMSG_MOVE_FEATHER_FALL))
	sub.PackedGUID(me)
	sub.U32(6)
	feed(t, s, wow.SMSG_MULTIPLE_MOVES, func(w *wow.Writer) {
		w.U32(uint32(len(sub.Bytes()) + 1))
		w.U8(uint8(len(sub.Bytes())))
		w.Raw(sub.Bytes())
	})
	if c, mi, _ = readAck(t, await(t, fake, wow.CMSG_MOVE_FEATHER_FALL_ACK)); c != 6 || mi.Flags&wow.MoveWaterWalking == 0 || mi.Flags&wow.MoveFallingSlow == 0 {
		t.Fatalf("bundled feather fall ack %d %+v", c, mi)
	}
	feed(t, s, wow.SMSG_FORCE_MOVE_ROOT, forced(77, 8, nil)) // another mover: ignored
	if fake.Count(wow.CMSG_FORCE_MOVE_ROOT_ACK) != 1 {
		t.Fatal("acked a packet for another mover")
	}
	job, _ := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 150, Y: 100, Z: 10})
	feed(t, s, wow.SMSG_CLIENT_CONTROL_UPDATE, func(w *wow.Writer) { w.PackedGUID(me); w.U8(0) })
	if j := waitJob(t, s, job.Id); j.State != kit.StateFailed || snap(t, s).Phase != "no_control" {
		t.Fatalf("losing control: %v", j)
	}
}

func TestDeadCharacterCannotMoveUntilReleased(t *testing.T) {
	s, _ := setup(t)
	fields := map[uint16]uint32{wow.UnitFieldHealth: 0, wow.UnitFieldMaxHealth: 100}
	feed(t, s, wow.SMSG_UPDATE_OBJECT, func(w *wow.Writer) {
		w.Raw(wow.NewUpdate().CreateLiving(me, wow.TypePlayer, true, wow.MovementInfo{Pos: start}, wow.DefaultSpeeds, fields).Bytes())
	})
	if _, err := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 110, Y: 100, Z: 10}); status.Code(err) != codes.FailedPrecondition || snap(t, s).Phase != "dead" {
		t.Fatalf("dead move: %v", err)
	}
	feed(t, s, wow.SMSG_COMPRESSED_UPDATE_OBJECT, func(w *wow.Writer) {
		w.Raw(wow.Compress(wow.NewUpdate().Values(me, map[uint16]uint32{wow.UnitFieldHealth: 1, wow.PlayerFlags: wow.PlayerFlagGhost}).Bytes()))
	})
	if _, err := s.MoveTo(t.Context(), &movementv1.MoveRequest{X: 110, Y: 100, Z: 10}); err != nil {
		t.Fatalf("ghost move: %v", err)
	}
}

func TestMalformedPacketsAreContained(t *testing.T) {
	s, _ := setup(t)
	for _, op := range []uint32{wow.SMSG_LOGIN_VERIFY_WORLD, wow.SMSG_UPDATE_OBJECT, wow.SMSG_COMPRESSED_UPDATE_OBJECT, wow.SMSG_NEW_WORLD,
		wow.MSG_MOVE_TELEPORT_ACK, wow.SMSG_FORCE_RUN_SPEED_CHANGE, wow.SMSG_FORCE_MOVE_ROOT, wow.SMSG_MOVE_WATER_WALK,
		wow.SMSG_MOVE_KNOCK_BACK, wow.SMSG_MOVE_SET_COLLISION_HGT, wow.SMSG_MULTIPLE_MOVES} {
		for _, payload := range [][]byte{nil, {0xFF}, {1, 42, 0}} {
			if _, err := s.OnPacket(t.Context(), &modv1.WorldPacket{Opcode: op, Payload: payload}); err != nil {
				t.Fatalf("%s returned %v", wow.OpName(op), err)
			}
		}
	}
	ev, _ := s.Events(t.Context(), &kitv1.EventsRequest{Limit: 200})
	bad := 0
	for _, e := range ev.Events {
		if e.Type == "bad_packet" {
			bad++
		}
	}
	if bad == 0 {
		t.Fatal("malformed packets must be logged")
	}
}
