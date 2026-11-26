// Package service implements the movement module: the character's position
// authority, locomotion, and acknowledgements for server-forced movement.
package service

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	kitv1 "agentwow-core/movement/src/api/kitv1"
	movementv1 "agentwow-core/movement/src/api/movementv1"
	"agentwow-core/movement/src/kit"
	"agentwow-core/movement/src/wow"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	tick         = 100 * time.Millisecond
	heartbeat    = 500 * time.Millisecond // real clients send MSG_MOVE_HEARTBEAT twice a second
	maxWaypoints = 256
	maxMoveTime  = 15 * time.Minute
	sendTimeout  = 3 * time.Second
	arriveSlack  = 0.05
)

var errTeleported = errors.New("teleported by the server")

type speedOp struct {
	index int
	ack   uint32
	run   bool // SMSG_FORCE_RUN_SPEED_CHANGE carries an extra byte
	name  string
}

type flagOp struct {
	flag    uint32
	apply   bool
	ack     uint32
	applied bool // ack ends with a u32 applied value
}

var (
	speedOps = map[uint32]speedOp{
		wow.SMSG_FORCE_WALK_SPEED_CHANGE:        {wow.SpeedWalk, wow.CMSG_FORCE_WALK_SPEED_CHANGE_ACK, false, "walk"},
		wow.SMSG_FORCE_RUN_SPEED_CHANGE:         {wow.SpeedRun, wow.CMSG_FORCE_RUN_SPEED_CHANGE_ACK, true, "run"},
		wow.SMSG_FORCE_RUN_BACK_SPEED_CHANGE:    {wow.SpeedRunBack, wow.CMSG_FORCE_RUN_BACK_SPEED_CHANGE_ACK, false, "run_back"},
		wow.SMSG_FORCE_SWIM_SPEED_CHANGE:        {wow.SpeedSwim, wow.CMSG_FORCE_SWIM_SPEED_CHANGE_ACK, false, "swim"},
		wow.SMSG_FORCE_SWIM_BACK_SPEED_CHANGE:   {wow.SpeedSwimBack, wow.CMSG_FORCE_SWIM_BACK_SPEED_CHANGE_ACK, false, "swim_back"},
		wow.SMSG_FORCE_TURN_RATE_CHANGE:         {wow.SpeedTurn, wow.CMSG_FORCE_TURN_RATE_CHANGE_ACK, false, "turn_rate"},
		wow.SMSG_FORCE_FLIGHT_SPEED_CHANGE:      {wow.SpeedFlight, wow.CMSG_FORCE_FLIGHT_SPEED_CHANGE_ACK, false, "flight"},
		wow.SMSG_FORCE_FLIGHT_BACK_SPEED_CHANGE: {wow.SpeedFlightBack, wow.CMSG_FORCE_FLIGHT_BACK_SPEED_CHANGE_ACK, false, "flight_back"},
		wow.SMSG_FORCE_PITCH_RATE_CHANGE:        {wow.SpeedPitch, wow.CMSG_FORCE_PITCH_RATE_CHANGE_ACK, false, "pitch_rate"},
	}
	flagOps = map[uint32]flagOp{
		wow.SMSG_MOVE_WATER_WALK:      {wow.MoveWaterWalking, true, wow.CMSG_MOVE_WATER_WALK_ACK, true},
		wow.SMSG_MOVE_LAND_WALK:       {wow.MoveWaterWalking, false, wow.CMSG_MOVE_WATER_WALK_ACK, true},
		wow.SMSG_MOVE_SET_HOVER:       {wow.MoveHover, true, wow.CMSG_MOVE_HOVER_ACK, true},
		wow.SMSG_MOVE_UNSET_HOVER:     {wow.MoveHover, false, wow.CMSG_MOVE_HOVER_ACK, true},
		wow.SMSG_MOVE_FEATHER_FALL:    {wow.MoveFallingSlow, true, wow.CMSG_MOVE_FEATHER_FALL_ACK, true},
		wow.SMSG_MOVE_NORMAL_FALL:     {wow.MoveFallingSlow, false, wow.CMSG_MOVE_FEATHER_FALL_ACK, true},
		wow.SMSG_MOVE_SET_CAN_FLY:     {wow.MoveCanFly, true, wow.CMSG_MOVE_SET_CAN_FLY_ACK, true},
		wow.SMSG_MOVE_UNSET_CAN_FLY:   {wow.MoveCanFly, false, wow.CMSG_MOVE_SET_CAN_FLY_ACK, true},
		wow.SMSG_MOVE_GRAVITY_DISABLE: {wow.MoveDisableGravity, true, wow.CMSG_MOVE_GRAVITY_DISABLE_ACK, false},
		wow.SMSG_MOVE_GRAVITY_ENABLE:  {wow.MoveDisableGravity, false, wow.CMSG_MOVE_GRAVITY_ENABLE_ACK, false},
	}
)

// Service is the movement module.
type Service struct {
	movementv1.UnimplementedMovementServer
	session modv1.SessionClient
	self    uint64
	jobs    *kit.Jobs
	log     *kit.Log
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	clockMu   sync.Mutex
	clockBase uint32
	clockAt   time.Time

	// sendMu is held from state snapshot to send, so no packet can carry a
	// position older than one the server has already been told. Take it before mu.
	sendMu sync.Mutex
	mu     sync.Mutex
	st     state
}

type state struct {
	ready, loading, rooted, controlled, moving, walk bool
	healthKnown                                      bool
	mapID, epoch                                     uint32
	pos                                              wow.Vec3
	o                                                float32
	flags                                            uint32 // persistent server-granted movement flags
	speeds                                           [9]float32
	unitFlags, playerFlags, health                   uint32
	gen                                              uint64 // bumps on every new order
	path                                             []wow.Vec3
	within                                           float32
	done                                             chan error
	lastTick, lastSent                               time.Time
}

// New starts the movement module for the character self.
func New(ctx context.Context, session modv1.SessionClient, self uint64) *Service {
	ctx, cancel := context.WithCancel(ctx)
	s := &Service{session: session, self: self, jobs: kit.NewJobs(ctx, "move"), log: kit.NewLog(256), cancel: cancel, clockAt: time.Now()}
	s.st.controlled, s.st.speeds = true, wow.DefaultSpeeds
	if self == 0 {
		s.log.Add("module_error", "AGENT_WOW_CHARACTER_GUID is not set; server-forced movement cannot be acknowledged")
	}
	s.wg.Add(1)
	go s.drive(ctx)
	return s
}

// Close stops jobs and the driver.
func (s *Service) Close() {
	s.jobs.Drain("module stopping", 2*time.Second)
	s.cancel()
	s.wg.Wait()
}

// ---- RPCs ----

func (s *Service) GetState(context.Context, *emptypb.Empty) (*movementv1.MovementState, error) {
	return s.snapshot(), nil
}

func (s *Service) MoveTo(_ context.Context, req *movementv1.MoveRequest) (*kitv1.Job, error) {
	path := make([]wow.Vec3, 0, len(req.GetPath())+1)
	for _, p := range req.GetPath() {
		path = append(path, wow.Vec3{X: p.GetX(), Y: p.GetY(), Z: p.GetZ()})
	}
	if len(path) == 0 {
		if req.GetX() == 0 && req.GetY() == 0 && req.GetZ() == 0 {
			return nil, status.Error(codes.InvalidArgument, "set x, y, z or path")
		}
		path = append(path, wow.Vec3{X: req.GetX(), Y: req.GetY(), Z: req.GetZ()})
	}
	if len(path) > maxWaypoints {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d waypoints", maxWaypoints)
	}
	for _, p := range path {
		if !p.Valid() {
			return nil, status.Errorf(codes.InvalidArgument, "invalid waypoint %v", p)
		}
	}
	within := req.GetWithin()
	if math.IsNaN(float64(within)) || within < 0 || within > 100 {
		return nil, status.Error(codes.InvalidArgument, "within must be 0-100 yards")
	}
	s.mu.Lock()
	if _, why := s.blockedLocked(); why != "" {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, why)
	}
	s.st.gen++
	gen := s.st.gen
	speed := s.st.speeds[wow.SpeedRun]
	if req.GetWalk() {
		speed = s.st.speeds[wow.SpeedWalk]
	}
	travel := time.Duration(float64(pathLength(s.st.pos, path)) / float64(max(speed, 0.5)) * float64(time.Second))
	s.mu.Unlock()
	timeout := kit.Millis(req.GetTimeoutMs(), 2*travel+5*time.Second, maxMoveTime)
	job := s.jobs.Start("move", func(ctx context.Context, job *kit.Job) error {
		return s.runMove(ctx, job, gen, path, within, req.GetWalk(), timeout)
	})
	return job.Proto(), nil
}

func (s *Service) Face(ctx context.Context, req *movementv1.FaceRequest) (*movementv1.MovementState, error) {
	s.mu.Lock()
	if !s.st.ready {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "position not known yet")
	}
	o := wow.NormalizeAngle(req.GetOrientation())
	if p := req.GetPoint(); p != nil {
		o = s.st.pos.Angle(wow.Vec3{X: p.GetX(), Y: p.GetY(), Z: p.GetZ()})
	}
	if math.IsNaN(float64(o)) {
		s.mu.Unlock()
		return nil, status.Error(codes.InvalidArgument, "invalid orientation")
	}
	s.st.gen++
	s.mu.Unlock()
	s.jobs.CancelCurrent("replaced by face")
	s.sendMu.Lock()
	ts := s.clock(ctx)
	s.mu.Lock()
	op := wow.MSG_MOVE_SET_FACING
	if s.st.moving {
		op = wow.MSG_MOVE_STOP
		s.haltLocked(kit.Canceled("replaced by face"))
	}
	changed := op == wow.MSG_MOVE_STOP || angleDiff(o, s.st.o) > 0.001
	s.st.o = o
	payload := s.movePacketLocked(ts, 0)
	s.mu.Unlock()
	var err error
	if changed {
		err = s.sendLocked(ctx, op, payload)
	}
	s.sendMu.Unlock()
	if err != nil {
		return nil, kit.Safe(err)
	}
	return s.snapshot(), nil
}

func (s *Service) Stop(ctx context.Context, _ *emptypb.Empty) (*movementv1.MovementState, error) {
	s.halt(ctx, "stopped by request")
	return s.snapshot(), nil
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

// BeforeLogout stops the character; logout shares a 5 s budget across modules.
func (s *Service) BeforeLogout(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
	s.halt(ctx, "logging out")
	return &emptypb.Empty{}, nil
}

// OnPacket never fails: agent-wow ends the session when a packet handler errors.
func (s *Service) OnPacket(ctx context.Context, p *modv1.WorldPacket) (out *emptypb.Empty, _ error) {
	out = &emptypb.Empty{}
	defer kit.Recover(s.log, "packet "+wow.OpName(p.GetOpcode()))
	if err := s.handle(ctx, p.GetOpcode(), p.GetPayload()); err != nil {
		s.log.Add("bad_packet", fmt.Sprintf("%s: %v", wow.OpName(p.GetOpcode()), err))
	}
	return out, nil
}

// ---- locomotion ----

func (s *Service) runMove(ctx context.Context, job *kit.Job, gen uint64, path []wow.Vec3, within float32, walk bool, timeout time.Duration) error {
	done := make(chan error, 1)
	dest := path[len(path)-1]
	job.SetDetail("moving to %.1f, %.1f, %.1f", dest.X, dest.Y, dest.Z)
	s.sendMu.Lock()
	ts := s.clock(ctx)
	s.mu.Lock()
	if s.st.gen != gen {
		s.mu.Unlock()
		s.sendMu.Unlock()
		return kit.Canceled("superseded")
	}
	if _, why := s.blockedLocked(); why != "" {
		s.mu.Unlock()
		s.sendMu.Unlock()
		return errors.New(why)
	}
	wasMoving, wasWalking := s.st.moving, s.st.walk
	if s.st.done != nil {
		select {
		case s.st.done <- kit.Canceled("superseded"):
		default:
		}
	}
	s.st.path, s.st.within, s.st.walk, s.st.done = path, within, walk, done
	if len(path) == 1 && s.st.pos.Dist2D(dest) <= within+arriveSlack {
		s.st.moving, s.st.path, s.st.done = false, nil, nil
		payload := s.movePacketLocked(ts, 0)
		s.mu.Unlock()
		if wasMoving {
			s.sendLocked(ctx, wow.MSG_MOVE_STOP, payload)
		}
		s.sendMu.Unlock()
		s.arrived(job)
		return nil
	}
	heading := s.st.pos.Angle(path[0])
	var op uint32
	switch {
	case !wasMoving:
		op = wow.MSG_MOVE_START_FORWARD
	case angleDiff(heading, s.st.o) > 0.01 || wasWalking != walk:
		op = wow.MSG_MOVE_SET_FACING
	}
	now := time.Now()
	if !wasMoving {
		s.st.lastTick = now
	}
	s.st.o, s.st.moving = heading, true
	var payload []byte
	if op != 0 {
		payload = s.movePacketLocked(ts, s.movingFlagsLocked())
		s.st.lastSent = now
	}
	s.mu.Unlock()
	if op != 0 {
		if err := s.sendLocked(ctx, op, payload); err != nil {
			s.mu.Lock()
			if s.st.gen == gen {
				s.haltLocked(nil)
			}
			s.mu.Unlock()
			s.sendMu.Unlock()
			return fmt.Errorf("start moving: %w", err)
		}
	}
	s.sendMu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err == nil {
			s.arrived(job)
		}
		return err
	case <-ctx.Done():
		s.stopIfCurrent(context.WithoutCancel(ctx), gen, context.Cause(ctx))
		return context.Cause(ctx)
	case <-timer.C:
		err := fmt.Errorf("did not arrive within %s", timeout)
		s.stopIfCurrent(ctx, gen, err)
		return err
	}
}

func (s *Service) arrived(job *kit.Job) {
	s.mu.Lock()
	p := s.st.pos
	s.mu.Unlock()
	job.SetDetail("arrived at %.1f, %.1f, %.1f", p.X, p.Y, p.Z)
	job.SetResult("x", f1(p.X))
	job.SetResult("y", f1(p.Y))
	job.SetResult("z", f1(p.Z))
}

// halt cancels any order and stops the character.
func (s *Service) halt(ctx context.Context, why string) {
	s.mu.Lock()
	s.st.gen++
	gen := s.st.gen
	s.mu.Unlock()
	s.jobs.CancelCurrent(why)
	s.stopIfCurrent(ctx, gen, kit.Canceled(why))
}

// stopIfCurrent sends MSG_MOVE_STOP unless a newer order took over.
func (s *Service) stopIfCurrent(ctx context.Context, gen uint64, why error) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	ts := s.clock(ctx)
	s.mu.Lock()
	if s.st.gen != gen || !s.st.moving {
		s.mu.Unlock()
		return
	}
	s.haltLocked(why)
	payload := s.movePacketLocked(ts, 0)
	s.st.lastSent = time.Now()
	s.mu.Unlock()
	s.sendLocked(ctx, wow.MSG_MOVE_STOP, payload)
}

// haltLocked ends the current order without sending anything.
func (s *Service) haltLocked(err error) {
	s.st.moving, s.st.path = false, nil
	if s.st.done != nil {
		select {
		case s.st.done <- err:
		default:
		}
		s.st.done = nil
	}
}

func (s *Service) drive(ctx context.Context) {
	defer s.wg.Done()
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.step(ctx)
		}
	}
}

// step advances the character along its path and emits the packets a real
// client would: facing changes at waypoints, heartbeats, and a final stop.
func (s *Service) step(ctx context.Context) {
	s.mu.Lock()
	moving := s.st.moving
	s.mu.Unlock()
	if !moving {
		return
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	ts := s.clock(ctx)
	s.mu.Lock()
	if !s.st.moving {
		s.mu.Unlock()
		return
	}
	if _, why := s.blockedLocked(); why != "" {
		s.haltLocked(errors.New(why))
		s.mu.Unlock()
		s.log.Add("move_interrupted", why)
		return
	}
	now := time.Now()
	dt := float32(now.Sub(s.st.lastTick).Seconds())
	s.st.lastTick = now
	speed := s.st.speeds[wow.SpeedRun]
	if s.st.walk {
		speed = s.st.speeds[wow.SpeedWalk]
	}
	arrived, turned := s.advanceLocked(speed * dt)
	var op, flags uint32
	switch {
	case arrived:
		op = wow.MSG_MOVE_STOP
	case turned:
		op, flags = wow.MSG_MOVE_SET_FACING, s.movingFlagsLocked()
	case now.Sub(s.st.lastSent) >= heartbeat:
		op, flags = wow.MSG_MOVE_HEARTBEAT, s.movingFlagsLocked()
	default:
		s.mu.Unlock()
		return
	}
	payload := s.movePacketLocked(ts, flags)
	s.st.lastSent = now
	var done chan error
	if arrived {
		done = s.st.done
		s.st.moving, s.st.path, s.st.done = false, nil, nil
	}
	s.mu.Unlock()
	err := s.sendLocked(ctx, op, payload)
	switch {
	case arrived && done != nil:
		if err != nil {
			err = fmt.Errorf("stop packet: %w", err)
		}
		done <- err
	case err != nil:
		s.mu.Lock()
		s.haltLocked(fmt.Errorf("%s failed: %w", wow.OpName(op), err))
		s.mu.Unlock()
	}
}

// advanceLocked moves step yards along the path; z follows each segment linearly.
func (s *Service) advanceLocked(step float32) (arrived, turned bool) {
	for len(s.st.path) > 0 {
		target := s.st.path[0]
		last := len(s.st.path) == 1
		limit := s.st.pos.Dist2D(target)
		if last {
			limit -= s.st.within
			if limit <= arriveSlack {
				return true, turned
			}
		}
		if step < limit {
			s.st.pos = s.st.pos.Toward(target, step)
			return false, turned
		}
		s.st.pos = s.st.pos.Toward(target, max(limit, 0))
		step -= max(limit, 0)
		if last {
			return true, turned
		}
		s.st.path = s.st.path[1:]
		if o := s.st.pos.Angle(s.st.path[0]); angleDiff(o, s.st.o) > 0.01 {
			s.st.o, turned = o, true
		}
	}
	return true, turned
}

// ---- packets ----

func (s *Service) handle(ctx context.Context, op uint32, b []byte) error {
	r := wow.NewReader(b)
	switch op {
	case wow.SMSG_LOGIN_VERIFY_WORLD:
		m, pos, o := r.U32(), r.Vec3(), r.F32()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.st.mapID, s.st.pos, s.st.o, s.st.ready, s.st.loading = m, pos, o, true, false
		s.st.epoch++
		s.mu.Unlock()
		s.log.Add("in_world", fmt.Sprintf("in world on map %d at %.1f, %.1f, %.1f", m, pos.X, pos.Y, pos.Z), "map", u32s(m))
	case wow.SMSG_UPDATE_OBJECT, wow.SMSG_COMPRESSED_UPDATE_OBJECT:
		if op == wow.SMSG_COMPRESSED_UPDATE_OBJECT {
			var err error
			if b, err = wow.Decompress(b); err != nil {
				return err
			}
		}
		blocks, err := wow.ParseUpdate(b)
		s.applySelf(blocks)
		return err
	case wow.SMSG_TRANSFER_PENDING:
		m := r.U32()
		s.mu.Lock()
		s.st.loading = true
		s.haltLocked(errors.New("map transfer started"))
		s.mu.Unlock()
		s.log.Add("map_transfer", fmt.Sprintf("transferring to map %d", m), "map", u32s(m))
	case wow.SMSG_TRANSFER_ABORTED:
		s.mu.Lock()
		s.st.loading = false
		s.mu.Unlock()
		s.log.Add("map_transfer_aborted", "map transfer aborted")
	case wow.SMSG_NEW_WORLD:
		m, pos, o := r.U32(), r.Vec3(), r.F32()
		if err := r.Err(); err != nil {
			return err
		}
		s.sendMu.Lock()
		s.mu.Lock()
		s.haltLocked(errTeleported)
		s.st.mapID, s.st.pos, s.st.o, s.st.loading, s.st.ready = m, pos, o, false, true
		s.st.epoch++
		s.mu.Unlock()
		// agent-wow's core never acknowledges far teleports; without this the
		// character stays in limbo after hearthstones, portals, and dungeon deaths.
		err := s.sendLocked(ctx, wow.MSG_MOVE_WORLDPORT_ACK, nil)
		s.sendMu.Unlock()
		s.log.Add("map_changed", fmt.Sprintf("arrived on map %d at %.1f, %.1f, %.1f", m, pos.X, pos.Y, pos.Z), "map", u32s(m))
		return err
	case wow.MSG_MOVE_TELEPORT_ACK:
		guid, counter := r.PackedGUID(), r.U32()
		var mi wow.MovementInfo
		mi.Read(r)
		if err := r.Err(); err != nil || guid != s.self {
			return err
		}
		s.sendMu.Lock()
		ts := s.clock(ctx)
		s.mu.Lock()
		s.haltLocked(errTeleported)
		s.st.pos, s.st.o = mi.Pos, mi.O
		s.st.epoch++
		s.mu.Unlock()
		w := wow.NewWriter(16)
		w.PackedGUID(s.self)
		w.U32(counter)
		w.U32(ts)
		err := s.sendLocked(ctx, wow.MSG_MOVE_TELEPORT_ACK, w.Bytes())
		s.sendMu.Unlock()
		s.log.Add("teleported", fmt.Sprintf("teleported to %.1f, %.1f, %.1f", mi.Pos.X, mi.Pos.Y, mi.Pos.Z))
		return err
	case wow.SMSG_FORCE_MOVE_ROOT, wow.SMSG_FORCE_MOVE_UNROOT:
		guid, counter := r.PackedGUID(), r.U32()
		if err := r.Err(); err != nil || guid != s.self {
			return err
		}
		apply := op == wow.SMSG_FORCE_MOVE_ROOT
		ackOp, extra := wow.CMSG_FORCE_MOVE_UNROOT_ACK, uint32(0)
		if apply {
			ackOp, extra = wow.CMSG_FORCE_MOVE_ROOT_ACK, wow.MoveRoot
		}
		err := s.ack(ctx, ackOp, counter, func(st *state) {
			st.rooted = apply
			if apply {
				s.haltLocked(errors.New("rooted"))
			}
		}, extra, nil)
		s.log.Add(map[bool]string{true: "rooted", false: "unrooted"}[apply], "server changed root state")
		return err
	case wow.SMSG_MOVE_SET_COLLISION_HGT:
		guid, counter, h := r.PackedGUID(), r.U32(), r.F32()
		if err := r.Err(); err != nil || guid != s.self {
			return err
		}
		return s.ack(ctx, wow.CMSG_MOVE_SET_COLLISION_HGT_ACK, counter, nil, 0, func(w *wow.Writer) { w.F32(h) })
	case wow.SMSG_MOVE_KNOCK_BACK:
		guid, counter := r.PackedGUID(), r.U32()
		r.Skip(16)
		if err := r.Err(); err != nil || guid != s.self {
			return err
		}
		s.log.Add("knocked_back", "knocked back by the server")
		return s.ack(ctx, wow.CMSG_MOVE_KNOCK_BACK_ACK, counter, func(st *state) {
			s.haltLocked(errors.New("knocked back"))
			st.epoch++
		}, 0, nil)
	case wow.SMSG_CLIENT_CONTROL_UPDATE:
		guid, allow := r.PackedGUID(), r.U8() != 0
		if err := r.Err(); err != nil || guid != s.self {
			return err
		}
		s.mu.Lock()
		changed := s.st.controlled != allow
		s.st.controlled = allow
		if !allow {
			s.haltLocked(errors.New("lost control of the character"))
		}
		s.mu.Unlock()
		if changed {
			s.log.Add(map[bool]string{true: "control_regained", false: "control_lost"}[allow], "client control changed")
		}
	case wow.SMSG_MULTIPLE_MOVES:
		r.Skip(4)
		for r.Len() > 0 {
			sub := r.Bytes(int(r.U8()))
			if r.Err() != nil || len(sub) < 2 {
				return errors.New("malformed SMSG_MULTIPLE_MOVES")
			}
			if err := s.handle(ctx, uint32(binary.LittleEndian.Uint16(sub)), sub[2:]); err != nil {
				return err
			}
		}
	default:
		if sp, ok := speedOps[op]; ok {
			guid, counter := r.PackedGUID(), r.U32()
			if sp.run {
				r.Skip(1)
			}
			speed := r.F32()
			if err := r.Err(); err != nil || guid != s.self {
				return err
			}
			if !(speed > 0 && speed < 1000) {
				return fmt.Errorf("implausible %s speed %v", sp.name, speed)
			}
			// The ack must repeat the server's value exactly: AzerothCore kicks
			// clients that report a faster speed than it set.
			err := s.ack(ctx, sp.ack, counter, func(st *state) { st.speeds[sp.index] = speed }, 0, func(w *wow.Writer) { w.F32(speed) })
			s.log.Add("speed_changed", fmt.Sprintf("%s speed is now %.2f", sp.name, speed), "kind", sp.name, "speed", f1(speed))
			return err
		}
		if fl, ok := flagOps[op]; ok {
			guid, counter := r.PackedGUID(), r.U32()
			if err := r.Err(); err != nil || guid != s.self {
				return err
			}
			var trailer func(*wow.Writer)
			if fl.applied {
				v := uint32(0)
				if fl.apply {
					v = 1
				}
				trailer = func(w *wow.Writer) { w.U32(v) }
			}
			return s.ack(ctx, fl.ack, counter, func(st *state) {
				if fl.apply {
					st.flags |= fl.flag
				} else {
					st.flags &^= fl.flag
				}
			}, 0, trailer)
		}
	}
	return r.Err()
}

// ack applies a server-forced change and acknowledges it the way the client
// does: packed GUID, counter, current movement info, then an optional trailer.
func (s *Service) ack(ctx context.Context, op, counter uint32, change func(*state), extra uint32, trailer func(*wow.Writer)) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	ts := s.clock(ctx)
	s.mu.Lock()
	if change != nil {
		change(&s.st)
	}
	if s.st.moving {
		extra |= s.movingFlagsLocked()
		s.st.lastSent = time.Now()
	}
	w := wow.NewWriter(64)
	w.PackedGUID(s.self)
	w.U32(counter)
	mi := s.infoLocked(ts, extra)
	mi.Write(w)
	s.mu.Unlock()
	if trailer != nil {
		trailer(w)
	}
	return s.sendLocked(ctx, op, w.Bytes())
}

func (s *Service) applySelf(blocks []wow.Block) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range blocks {
		if b.GUID != s.self || s.self == 0 {
			continue
		}
		if m := b.Movement; m != nil && m.Living() {
			if m.Speeds[wow.SpeedRun] > 0 {
				s.st.speeds = m.Speeds
			}
			s.st.flags = s.st.flags&^wow.MoveMaskPersistent | m.Info.Flags&wow.MoveMaskPersistent
			if !s.st.moving && m.Pos.Valid() {
				s.st.pos, s.st.o, s.st.ready = m.Pos, m.O, true
			}
		}
		for _, f := range b.Values {
			switch f.Index {
			case wow.UnitFieldFlags:
				s.st.unitFlags = f.Value
			case wow.UnitFieldHealth:
				s.st.health, s.st.healthKnown = f.Value, true
			case wow.PlayerFlags:
				s.st.playerFlags = f.Value
			}
		}
	}
}

// ---- helpers ----

func (s *Service) snapshot() *movementv1.MovementState {
	s.mu.Lock()
	phase, _ := s.blockedLocked()
	if phase == "" {
		phase = "idle"
		if s.st.moving {
			phase = "moving"
		}
	}
	st := &movementv1.MovementState{
		Guid: s.self, Map: s.st.mapID, X: s.st.pos.X, Y: s.st.pos.Y, Z: s.st.pos.Z, Orientation: s.st.o,
		Phase: phase, Moving: s.st.moving, Rooted: s.st.rooted, Controlled: s.st.controlled, Ready: s.st.ready,
		RunSpeed: s.st.speeds[wow.SpeedRun], WalkSpeed: s.st.speeds[wow.SpeedWalk], Flags: s.st.flags, Epoch: s.st.epoch,
	}
	if n := len(s.st.path); s.st.moving && n > 0 {
		d := s.st.path[n-1]
		st.Destination = &kitv1.Point{X: d.X, Y: d.Y, Z: d.Z}
		st.Remaining = max(0, pathLength(s.st.pos, s.st.path)-s.st.within)
	}
	s.mu.Unlock()
	if j := s.jobs.Current(); j != nil {
		st.Job = j.Proto()
	}
	return st
}

// blockedLocked returns a phase and reason when the character cannot move.
func (s *Service) blockedLocked() (phase, reason string) {
	switch {
	case !s.st.ready:
		return "unknown", "position not known yet (not in world)"
	case s.st.loading:
		return "loading", "map transfer in progress"
	case s.st.healthKnown && s.st.health == 0 && s.st.playerFlags&wow.PlayerFlagGhost == 0:
		return "dead", "character is dead; release the spirit first"
	case !s.st.controlled:
		return "no_control", "client has no control (feared, charmed, or possessed)"
	case s.st.rooted:
		return "rooted", "character is rooted"
	case s.st.unitFlags&(wow.UnitFlagStunned|wow.UnitFlagDisableMove) != 0:
		return "stunned", "character is stunned"
	case s.st.unitFlags&wow.UnitFlagTaxiFlight != 0:
		return "flight", "character is on a flight path"
	}
	return "", ""
}

func (s *Service) movingFlagsLocked() uint32 {
	if s.st.walk {
		return wow.MoveForward | wow.MoveWalking
	}
	return wow.MoveForward
}

func (s *Service) infoLocked(ts, extra uint32) wow.MovementInfo {
	return wow.MovementInfo{Flags: s.st.flags | extra, Time: ts, Pos: s.st.pos, O: s.st.o}
}

func (s *Service) movePacketLocked(ts, extra uint32) []byte {
	w := wow.NewWriter(48)
	w.PackedGUID(s.self)
	mi := s.infoLocked(ts, extra)
	mi.Write(w)
	return w.Bytes()
}

// sendLocked sends one packet; call it holding sendMu but not mu.
func (s *Service) sendLocked(ctx context.Context, op uint32, payload []byte) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	_, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: op, Payload: payload})
	if err != nil {
		s.log.Add("send_failed", fmt.Sprintf("%s: %v", wow.OpName(op), err))
	}
	return err
}

// clock returns the session clock used for movement timestamps, falling back
// to a local estimate if the callback fails.
func (s *Service) clock(ctx context.Context) uint32 {
	cctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	c, err := s.session.GetClock(cctx, &emptypb.Empty{})
	s.clockMu.Lock()
	defer s.clockMu.Unlock()
	if err == nil {
		s.clockBase, s.clockAt = c.GetClientTimeMs(), time.Now()
		return s.clockBase
	}
	return s.clockBase + uint32(time.Since(s.clockAt).Milliseconds())
}

func pathLength(from wow.Vec3, path []wow.Vec3) float32 {
	var d float32
	for _, p := range path {
		d += from.Dist2D(p)
		from = p
	}
	return d
}

func angleDiff(a, b float32) float32 {
	d := float64(wow.NormalizeAngle(a - b))
	if d > math.Pi {
		d = 2*math.Pi - d
	}
	return float32(d)
}

func f1(v float32) string  { return strconv.FormatFloat(float64(v), 'f', 1, 32) }
func u32s(v uint32) string { return strconv.FormatUint(uint64(v), 10) }
