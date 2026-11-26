// Package service implements the world module: a model of every object the
// server reports, with names, positions, hostility, inventory, and the
// character's own stats.
package service

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	kitv1 "agentwow-core/world/src/api/kitv1"
	movementv1 "agentwow-core/world/src/api/movementv1"
	worldv1 "agentwow-core/world/src/api/worldv1"
	"agentwow-core/world/src/kit"
	"agentwow-core/world/src/wow"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	maxFields  = 2048
	queryRetry = 10 * time.Second
)

var moveOps = map[uint32]bool{
	wow.MSG_MOVE_START_FORWARD: true, wow.MSG_MOVE_START_BACKWARD: true, wow.MSG_MOVE_STOP: true,
	wow.MSG_MOVE_START_STRAFE_LEFT: true, wow.MSG_MOVE_START_STRAFE_RIGHT: true, wow.MSG_MOVE_STOP_STRAFE: true,
	wow.MSG_MOVE_JUMP: true, wow.MSG_MOVE_START_TURN_LEFT: true, wow.MSG_MOVE_START_TURN_RIGHT: true,
	wow.MSG_MOVE_STOP_TURN: true, wow.MSG_MOVE_SET_FACING: true, wow.MSG_MOVE_HEARTBEAT: true,
	wow.MSG_MOVE_FALL_LAND: true, wow.MSG_MOVE_START_SWIM: true, wow.MSG_MOVE_STOP_SWIM: true, wow.MSG_MOVE_TELEPORT: true,
}

type qkind uint8

const (
	qName qkind = iota
	qCreature
	qGameObject
	qItem
)

type qkey struct {
	kind qkind
	id   uint64
}

type query struct {
	key  qkey
	guid uint64
}

func (q query) packet() (uint32, []byte) {
	w := wow.NewWriter(12)
	switch q.key.kind {
	case qName:
		w.U64(q.key.id)
		return wow.CMSG_NAME_QUERY, w.Bytes()
	case qCreature:
		w.U32(uint32(q.key.id))
		w.U64(q.guid)
		return wow.CMSG_CREATURE_QUERY, w.Bytes()
	case qGameObject:
		w.U32(uint32(q.key.id))
		w.U64(q.guid)
		return wow.CMSG_GAMEOBJECT_QUERY, w.Bytes()
	}
	w.U32(uint32(q.key.id))
	return wow.CMSG_ITEM_QUERY_SINGLE, w.Bytes()
}

type object struct {
	guid      uint64
	typeID    uint8
	fields    []uint32
	pos       wow.Vec3
	o         float32
	moveFlags uint32
	from, to  wow.Vec3 // active server path
	start     time.Time
	dur       time.Duration
}

func (o *object) field(i int) uint32 {
	if i >= 0 && i < len(o.fields) {
		return o.fields[i]
	}
	return 0
}

func (o *object) guid64(i int) uint64   { return uint64(o.field(i)) | uint64(o.field(i+1))<<32 }
func (o *object) float(i int) float32   { return math.Float32frombits(o.field(i)) }
func (o *object) byteOf(i, n int) uint8 { return uint8(o.field(i) >> (8 * n)) }
func (o *object) unit() bool            { return o.typeID == wow.TypeUnit || o.typeID == wow.TypePlayer }

func (o *object) set(f wow.Field) {
	i := int(f.Index)
	if i >= maxFields {
		return
	}
	if i >= len(o.fields) {
		o.fields = append(o.fields, make([]uint32, i+1-len(o.fields))...)
	}
	o.fields[i] = f.Value
}

// position interpolates along a server-driven path.
func (o *object) position(now time.Time) wow.Vec3 {
	if o.dur > 0 {
		if t := float32(now.Sub(o.start)) / float32(o.dur); t < 1 {
			return o.from.Lerp(o.to, max(t, 0))
		}
		o.pos, o.dur = o.to, 0
	}
	return o.pos
}

// Service is the world module.
type Service struct {
	worldv1.UnimplementedWorldServer
	session modv1.SessionClient
	id      kit.Identity
	self    uint64
	log     *kit.Log
	queries chan query
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	mu        sync.Mutex
	mapID     uint32
	selfPos   wow.Vec3
	objects   map[uint64]*object
	names     map[uint64]wow.NameInfo
	creatures map[uint32]wow.CreatureInfo
	gobjects  map[uint32]wow.GameObjectInfo
	items     map[uint32]wow.ItemInfo
	asked     map[qkey]time.Time
	inflight  map[qkey]time.Time // lookups awaiting replies
	queued    map[qkey]bool
	replied   chan struct{}
	targeting map[uint64]bool
}

// New starts the world module.
func New(ctx context.Context, session modv1.SessionClient, id kit.Identity) *Service {
	ctx, cancel := context.WithCancel(ctx)
	s := &Service{session: session, id: id, self: id.CharacterGUID, log: kit.NewLog(512), queries: make(chan query, 1024), cancel: cancel,
		objects: map[uint64]*object{}, names: map[uint64]wow.NameInfo{}, creatures: map[uint32]wow.CreatureInfo{},
		gobjects: map[uint32]wow.GameObjectInfo{}, items: map[uint32]wow.ItemInfo{}, asked: map[qkey]time.Time{}, targeting: map[uint64]bool{},
		inflight: map[qkey]time.Time{}, queued: map[qkey]bool{}, replied: make(chan struct{}, 1)}
	s.wg.Add(1)
	go s.querier(ctx)
	return s
}

// Close stops the query sender.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

// ---- RPCs ----

func (s *Service) GetSelf(ctx context.Context, _ *emptypb.Empty) (*worldv1.Self, error) {
	mv := s.movementState(ctx)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &worldv1.Self{Guid: s.self, Name: s.id.CharacterName, Map: s.mapID, X: s.selfPos.X, Y: s.selfPos.Y, Z: s.selfPos.Z}
	if o := s.objects[s.self]; o != nil {
		p := o.position(now)
		out.X, out.Y, out.Z, out.Orientation = p.X, p.Y, p.Z, o.o
		b0 := o.field(wow.UnitFieldBytes0)
		out.Race, out.Class, out.Gender = wow.RaceName(uint8(b0)), wow.ClassName(uint8(b0>>8)), wow.GenderName(uint8(b0>>16))
		pt := int(b0 >> 24)
		out.PowerType = wow.PowerName(uint8(pt))
		if pt < 7 {
			out.Power, out.MaxPower = o.field(wow.UnitFieldPower1+pt), o.field(wow.UnitFieldMaxPower1+pt)
			if pt == 1 || pt == 6 { // stored in tenths
				out.Power, out.MaxPower = out.Power/10, out.MaxPower/10
			}
		}
		out.Level, out.Health, out.MaxHealth = o.field(wow.UnitFieldLevel), o.field(wow.UnitFieldHealth), o.field(wow.UnitFieldMaxHealth)
		out.Xp, out.NextLevelXp, out.Money = o.field(wow.PlayerXP), o.field(wow.PlayerNextLevelXP), o.field(wow.PlayerFieldCoinage)
		out.InCombat = o.field(wow.UnitFieldFlags)&wow.UnitFlagInCombat != 0
		out.Ghost = o.field(wow.PlayerFlags)&wow.PlayerFlagGhost != 0
		out.Dead = out.Health == 0 || out.Ghost
		out.Target, out.TalentPoints, out.Faction = o.guid64(wow.UnitFieldTarget), o.field(wow.PlayerCharacterPoints1), o.field(wow.UnitFieldFactionTemplate)
		for i := range wow.PlayerQuestLogCount {
			base := wow.PlayerQuestLog1_1 + i*wow.PlayerQuestLogSize
			id := o.field(base)
			if id == 0 {
				continue
			}
			st := o.field(base + 1)
			q := &worldv1.QuestLogEntry{QuestId: id, Complete: st&1 != 0, Failed: st&2 != 0}
			for j := range 4 {
				q.Counts = append(q.Counts, o.field(base+2+j/2)>>(16*(j%2))&0xFFFF)
			}
			out.Quests = append(out.Quests, q)
		}
	}
	if mv != nil && mv.GetReady() {
		out.Map, out.X, out.Y, out.Z, out.Orientation = mv.GetMap(), mv.GetX(), mv.GetY(), mv.GetZ(), mv.GetOrientation()
		out.MovementPhase = mv.GetPhase()
	}
	return out, nil
}

func (s *Service) Nearby(ctx context.Context, req *worldv1.NearbyRequest) (*worldv1.NearbyResponse, error) {
	radius := req.GetRadius()
	if !(radius > 0) {
		radius = 50
	}
	radius = min(radius, 500)
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 25
	}
	limit = min(limit, 200)
	kind, name, role := strings.ToLower(req.GetKind()), strings.ToLower(req.GetName()), strings.ToLower(req.GetRole())
	mv := s.movementState(ctx)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	origin := s.originLocked(mv, now)
	var out []*worldv1.Entity
	for _, o := range s.objects {
		if o.guid == s.self || o.typeID == wow.TypeItem || o.typeID == wow.TypeContainer {
			continue
		}
		e := s.entityLocked(o, origin, now)
		if e.Name == "" {
			s.enqueueLocked(o)
		}
		if e.Distance <= radius && match(e, req, kind, name, role) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Distance < out[j].Distance })
	resp := &worldv1.NearbyResponse{Total: uint32(len(out)), X: origin.X, Y: origin.Y, Z: origin.Z}
	resp.Entities = out[:min(len(out), limit)]
	return resp, nil
}

func (s *Service) GetObject(ctx context.Context, req *worldv1.ObjectRequest) (*worldv1.Entity, error) {
	mv := s.movementState(ctx)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objects[req.GetGuid()]
	if o == nil {
		return nil, status.Error(codes.NotFound, "object is not visible")
	}
	return s.entityLocked(o, s.originLocked(mv, now), now), nil
}

func (s *Service) GetInventory(context.Context, *emptypb.Empty) (*worldv1.Inventory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv := &worldv1.Inventory{}
	me := s.objects[s.self]
	if me == nil {
		return inv, nil
	}
	inv.Money = me.field(wow.PlayerFieldCoinage)
	add := func(g uint64, bag, slot uint32) {
		item := &worldv1.Item{Guid: g, Bag: bag, Slot: slot, Count: 1, Equipped: bag == wow.BagMain && slot < wow.SlotBagStart}
		if it := s.objects[g]; it != nil {
			s.enqueueLocked(it)
			s.fillItemLocked(item, it.field(wow.ObjectFieldEntry))
			item.Count = max(1, it.field(wow.ItemFieldStackCount))
			item.Durability, item.MaxDurability = it.field(wow.ItemFieldDurability), it.field(wow.ItemFieldMaxDurability)
		}
		inv.Items = append(inv.Items, item)
	}
	var free uint32
	for slot := range wow.SlotBackpackEnd {
		g := me.guid64(wow.PlayerFieldInvSlotHead + 2*slot)
		switch {
		case g != 0:
			add(g, wow.BagMain, uint32(slot))
		case slot >= wow.SlotBackpackStart:
			free++
		}
	}
	inv.TotalSlots = wow.SlotBackpackEnd - wow.SlotBackpackStart
	for bagSlot := wow.SlotBagStart; bagSlot < wow.SlotBackpackStart; bagSlot++ {
		bag := s.objects[me.guid64(wow.PlayerFieldInvSlotHead+2*bagSlot)]
		if bag == nil || bag.typeID != wow.TypeContainer {
			continue
		}
		n := min(bag.field(wow.ContainerFieldNumSlots), 36)
		inv.TotalSlots += n
		for i := range int(n) {
			if g := bag.guid64(wow.ContainerFieldSlot1 + 2*i); g != 0 {
				add(g, uint32(bagSlot), uint32(i))
			} else {
				free++
			}
		}
	}
	inv.FreeSlots = free
	return inv, nil
}

func (s *Service) ItemInfo(_ context.Context, req *worldv1.ItemInfoRequest) (*worldv1.ItemInfoResponse, error) {
	if len(req.GetEntries()) > 100 {
		return nil, status.Error(codes.InvalidArgument, "at most 100 entries")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	resp := &worldv1.ItemInfoResponse{}
	for _, e := range req.GetEntries() {
		if _, ok := s.items[e]; !ok {
			s.want(query{key: qkey{qItem, uint64(e)}})
			resp.Pending = append(resp.Pending, e)
			continue
		}
		item := &worldv1.Item{}
		s.fillItemLocked(item, e)
		resp.Items = append(resp.Items, item)
	}
	return resp, nil
}

func (s *Service) Events(_ context.Context, req *kitv1.EventsRequest) (*kitv1.EventsResponse, error) {
	return s.log.EventsRPC(req), nil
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

// ---- packets ----

func (s *Service) handle(op uint32, b []byte) error {
	r := wow.NewReader(b)
	switch op {
	case wow.SMSG_LOGIN_VERIFY_WORLD:
		m, pos := r.U32(), r.Vec3()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.mapID, s.selfPos = m, pos
		s.mu.Unlock()
	case wow.SMSG_NEW_WORLD:
		m, pos := r.U32(), r.Vec3()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.mapID, s.selfPos = m, pos
		clear(s.objects) // the server re-sends everything, including the character
		clear(s.targeting)
		s.mu.Unlock()
		s.log.Add("map_changed", fmt.Sprintf("now on map %d", m), "map", strconv.FormatUint(uint64(m), 10))
	case wow.SMSG_UPDATE_OBJECT, wow.SMSG_COMPRESSED_UPDATE_OBJECT:
		if op == wow.SMSG_COMPRESSED_UPDATE_OBJECT {
			var err error
			if b, err = wow.Decompress(b); err != nil {
				return err
			}
		}
		blocks, err := wow.ParseUpdate(b)
		s.apply(blocks)
		return err
	case wow.SMSG_DESTROY_OBJECT:
		g := r.U64()
		r.U8() // on death
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if g != s.self {
			delete(s.objects, g)
			delete(s.targeting, g)
		}
		s.mu.Unlock()
	case wow.SMSG_MONSTER_MOVE:
		m, err := wow.ParseMonsterMove(b)
		if err != nil {
			return err
		}
		s.mu.Lock()
		if o := s.objects[m.GUID]; o != nil {
			o.pos, o.dur = m.Start, 0
			if !m.Stopped() && m.Duration > 0 {
				o.from, o.to, o.start, o.dur = m.Start, m.Dest, time.Now(), time.Duration(m.Duration)*time.Millisecond
			}
		}
		s.mu.Unlock()
	case wow.SMSG_NAME_QUERY_RESPONSE:
		n, err := wow.ParseNameResponse(b)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.names[n.GUID] = n
		s.answeredLocked(qkey{qName, n.GUID})
		s.mu.Unlock()
	case wow.SMSG_CREATURE_QUERY_RESPONSE:
		c, err := wow.ParseCreatureResponse(b)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.creatures[c.Entry] = c
		s.answeredLocked(qkey{qCreature, uint64(c.Entry)})
		s.mu.Unlock()
	case wow.SMSG_GAMEOBJECT_QUERY_RESPONSE:
		g, err := wow.ParseGameObjectResponse(b)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.gobjects[g.Entry] = g
		s.answeredLocked(qkey{qGameObject, uint64(g.Entry)})
		s.mu.Unlock()
	case wow.SMSG_ITEM_QUERY_SINGLE_RESPONSE:
		it, err := wow.ParseItemResponse(b)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.items[it.Entry] = it
		s.answeredLocked(qkey{qItem, uint64(it.Entry)})
		s.mu.Unlock()
	default:
		if moveOps[op] { // another player's movement; trailing fields are ignored
			g := r.PackedGUID()
			var mi wow.MovementInfo
			mi.Read(r)
			if err := r.Err(); err != nil {
				return err
			}
			s.mu.Lock()
			if o := s.objects[g]; o != nil && g != s.self {
				o.pos, o.o, o.moveFlags, o.dur = mi.Pos, mi.O, mi.Flags, 0
			}
			s.mu.Unlock()
			return nil
		}
	}
	return r.Err()
}

func (s *Service) apply(blocks []wow.Block) {
	now := time.Now()
	var events [][]string
	s.mu.Lock()
	for _, b := range blocks {
		switch b.Type {
		case wow.UpdateCreate, wow.UpdateCreate2:
			o := &object{guid: b.GUID, typeID: b.TypeID, fields: make([]uint32, wow.FieldCount(b.TypeID))}
			s.objects[b.GUID] = o
			move(o, b.Movement, now)
			for _, f := range b.Values {
				o.set(f)
			}
			s.enqueueLocked(o)
			events = append(events, s.watchLocked(o)...)
		case wow.UpdateValues:
			o := s.objects[b.GUID]
			if o == nil {
				continue
			}
			if b.GUID == s.self {
				events = append(events, selfChanges(o, b.Values)...)
			}
			for _, f := range b.Values {
				o.set(f)
			}
			events = append(events, s.watchLocked(o)...)
		case wow.UpdateMovement:
			if o := s.objects[b.GUID]; o != nil {
				move(o, b.Movement, now)
			}
		case wow.UpdateOutOfRange:
			for _, g := range b.GUIDs {
				if g != s.self {
					delete(s.objects, g)
					delete(s.targeting, g)
				}
			}
		}
	}
	s.mu.Unlock()
	for _, e := range events {
		s.log.Add(e[0], e[1], e[2:]...)
	}
}

func move(o *object, m *wow.MovementBlock, now time.Time) {
	if m == nil {
		return
	}
	if m.HasPosition() {
		o.pos, o.o = m.Pos, m.O
	}
	if m.Living() {
		o.moveFlags, o.dur = m.Info.Flags, 0
		if sp := m.Spline; sp != nil && sp.Duration > sp.TimePassed {
			o.from, o.to, o.start, o.dur = m.Pos, sp.Final, now, time.Duration(sp.Duration-sp.TimePassed)*time.Millisecond
		}
	}
}

// watchLocked reports units that start targeting the character.
func (s *Service) watchLocked(o *object) [][]string {
	if !o.unit() || o.guid == s.self || s.self == 0 {
		return nil
	}
	on := o.guid64(wow.UnitFieldTarget) == s.self
	switch {
	case on && !s.targeting[o.guid]:
		s.targeting[o.guid] = true
		name := s.nameLocked(o)
		if name == "" {
			name = "a " + kindOf(o)
		}
		reaction := "unknown"
		if me := s.objects[s.self]; me != nil {
			reaction = wow.Reaction(me.field(wow.UnitFieldFactionTemplate), o.field(wow.UnitFieldFactionTemplate))
		}
		return [][]string{{"targeted", fmt.Sprintf("%s (level %d, %s) is targeting you", name, o.field(wow.UnitFieldLevel), reaction),
			"guid", strconv.FormatUint(o.guid, 10), "reaction", reaction}}
	case !on && s.targeting[o.guid]:
		delete(s.targeting, o.guid)
	}
	return nil
}

// selfChanges turns the character's field updates into events.
func selfChanges(o *object, vals []wow.Field) (ev [][]string) {
	next := make(map[uint16]uint32, len(vals))
	for _, f := range vals {
		next[f.Index] = f.Value
	}
	get := func(i int) (old, cur uint32) {
		old, cur = o.field(i), o.field(i)
		if v, ok := next[uint16(i)]; ok {
			cur = v
		}
		return old, cur
	}
	itoa := func(v uint32) string { return strconv.FormatUint(uint64(v), 10) }
	if old, cur := get(wow.UnitFieldLevel); cur > old && old != 0 {
		ev = append(ev, []string{"level_up", fmt.Sprintf("reached level %d", cur), "level", itoa(cur)})
	}
	oldFlags, curFlags := get(wow.PlayerFlags)
	oldHP, curHP := get(wow.UnitFieldHealth)
	wasGhost, isGhost := oldFlags&wow.PlayerFlagGhost != 0, curFlags&wow.PlayerFlagGhost != 0
	switch {
	case !wasGhost && isGhost:
		ev = append(ev, []string{"spirit_released", "released spirit; now a ghost"})
	case wasGhost && !isGhost, oldHP == 0 && curHP > 0 && !isGhost:
		ev = append(ev, []string{"resurrected", "resurrected"})
	case oldHP > 0 && curHP == 0:
		ev = append(ev, []string{"died", "the character died"})
	}
	if old, cur := get(wow.UnitFieldFlags); (old^cur)&wow.UnitFlagInCombat != 0 {
		if cur&wow.UnitFlagInCombat != 0 {
			ev = append(ev, []string{"combat_started", "entered combat"})
		} else {
			ev = append(ev, []string{"combat_ended", "left combat"})
		}
	}
	if old, cur := get(wow.PlayerFieldCoinage); old != cur {
		d := int64(cur) - int64(old)
		ev = append(ev, []string{"money_changed", fmt.Sprintf("money %+d copper (now %d)", d, cur), "delta", strconv.FormatInt(d, 10)})
	}
	if old, cur := get(wow.PlayerXP); cur > old {
		ev = append(ev, []string{"xp_gained", fmt.Sprintf("gained %d xp", cur-old), "xp", itoa(cur - old)})
	}
	return ev
}

// ---- model helpers (call with mu held) ----

func (s *Service) entityLocked(o *object, origin wow.Vec3, now time.Time) *worldv1.Entity {
	pos := o.position(now)
	e := &worldv1.Entity{Guid: o.guid, Kind: kindOf(o), Entry: o.field(wow.ObjectFieldEntry), Name: s.nameLocked(o),
		X: pos.X, Y: pos.Y, Z: pos.Z, Orientation: o.o, Distance: origin.Dist(pos)}
	switch o.typeID {
	case wow.TypeUnit, wow.TypePlayer:
		e.Level, e.Health, e.MaxHealth = o.field(wow.UnitFieldLevel), o.field(wow.UnitFieldHealth), o.field(wow.UnitFieldMaxHealth)
		e.Faction = o.field(wow.UnitFieldFactionTemplate)
		uf, dyn := o.field(wow.UnitFieldFlags), o.field(wow.UnitDynamicFlags)
		e.Dead = e.Health == 0 || dyn&wow.DynDead != 0
		e.Lootable = dyn&wow.DynLootable != 0
		e.TappedByOther = dyn&wow.DynTapped != 0 && dyn&wow.DynTappedByPlayer == 0
		e.InCombat = uf&wow.UnitFlagInCombat != 0
		e.Target = o.guid64(wow.UnitFieldTarget)
		e.TargetingMe = e.Target != 0 && e.Target == s.self
		e.Roles = wow.NPCRoles(o.field(wow.UnitNPCFlags))
		e.CombatReach = o.float(wow.UnitFieldCombatReach)
		e.Moving = o.dur > 0 || o.moveFlags&wow.MoveMaskMoving != 0
		e.Reaction = "unknown"
		if me := s.objects[s.self]; me != nil {
			e.Reaction = wow.Reaction(me.field(wow.UnitFieldFactionTemplate), e.Faction)
		}
		if o.typeID == wow.TypePlayer {
			e.Race, e.Class = wow.RaceName(o.byteOf(wow.UnitFieldBytes0, 0)), wow.ClassName(o.byteOf(wow.UnitFieldBytes0, 1))
			break
		}
		if c, ok := s.creatures[e.Entry]; ok && !c.Unknown {
			e.Title, e.CreatureType, e.Rank = c.Title, wow.CreatureTypeName(c.Type), wow.RankName(c.Rank)
		}
		e.Attackable = !e.Dead && !e.TappedByOther && (e.Reaction == "hostile" || e.Reaction == "neutral") &&
			uf&(wow.UnitFlagNonAttackable|wow.UnitFlagImmuneToPC|wow.UnitFlagNotSelectable) == 0
	case wow.TypeGameObject:
		e.ObjectType = wow.GameObjectTypeName(uint32(o.byteOf(wow.GameObjectBytes1, 1)))
	}
	return e
}

func (s *Service) nameLocked(o *object) string {
	switch o.typeID {
	case wow.TypePlayer:
		if o.guid == s.self {
			return s.id.CharacterName
		}
		return s.names[o.guid].Name
	case wow.TypeUnit:
		return s.creatures[o.field(wow.ObjectFieldEntry)].Name
	case wow.TypeGameObject:
		return s.gobjects[o.field(wow.ObjectFieldEntry)].Name
	case wow.TypeCorpse:
		if n := s.names[o.guid64(wow.CorpseFieldOwner)].Name; n != "" {
			return "corpse of " + n
		}
		return "corpse"
	case wow.TypeItem, wow.TypeContainer:
		return s.items[o.field(wow.ObjectFieldEntry)].Name
	}
	return ""
}

func (s *Service) fillItemLocked(item *worldv1.Item, entry uint32) {
	item.Entry = entry
	if info, ok := s.items[entry]; ok && !info.Unknown {
		item.Name, item.Quality, item.SellPrice = info.Name, wow.QualityName(info.Quality), info.SellPrice
		item.ItemClass, item.InventoryType = info.Class, info.InventoryType
	}
}

func (s *Service) originLocked(mv *movementv1.MovementState, now time.Time) wow.Vec3 {
	if mv != nil && mv.GetReady() {
		return wow.Vec3{X: mv.GetX(), Y: mv.GetY(), Z: mv.GetZ()}
	}
	if o := s.objects[s.self]; o != nil {
		return o.position(now)
	}
	return s.selfPos
}

func kindOf(o *object) string {
	switch o.typeID {
	case wow.TypePlayer:
		return "player"
	case wow.TypeUnit:
		if wow.High(o.guid) == wow.HighPet {
			return "pet"
		}
		return "creature"
	case wow.TypeGameObject:
		return "gameobject"
	case wow.TypeCorpse:
		return "corpse"
	case wow.TypeDynamicObject:
		return "dynamic"
	case wow.TypeItem, wow.TypeContainer:
		return "item"
	}
	return "object"
}

func match(e *worldv1.Entity, req *worldv1.NearbyRequest, kind, name, role string) bool {
	switch kind {
	case "", "any":
	case "unit":
		if e.Kind != "creature" && e.Kind != "pet" && e.Kind != "player" {
			return false
		}
	default:
		if e.Kind != kind {
			return false
		}
	}
	switch {
	case name != "" && !strings.Contains(strings.ToLower(e.Name), name),
		req.GetEntry() != 0 && e.Entry != req.GetEntry(),
		req.GetAlive() && (e.Dead || e.MaxHealth == 0),
		req.GetHostile() && e.Reaction != "hostile",
		req.GetAttackable() && !e.Attackable,
		req.GetLootable() && !e.Lootable,
		role != "" && !slices.Contains(e.Roles, role):
		return false
	}
	return true
}

// ---- queries ----

func (s *Service) enqueueLocked(o *object) {
	entry := uint64(o.field(wow.ObjectFieldEntry))
	switch o.typeID {
	case wow.TypePlayer:
		if o.guid != s.self {
			s.want(query{key: qkey{qName, o.guid}})
		}
	case wow.TypeUnit:
		if entry != 0 {
			s.want(query{qkey{qCreature, entry}, o.guid})
		}
	case wow.TypeGameObject:
		if entry != 0 {
			s.want(query{qkey{qGameObject, entry}, o.guid})
		}
	case wow.TypeItem, wow.TypeContainer:
		if entry != 0 {
			s.want(query{key: qkey{qItem, entry}})
		}
	case wow.TypeCorpse:
		if owner := o.guid64(wow.CorpseFieldOwner); owner != 0 {
			s.want(query{key: qkey{qName, owner}})
		}
	}
}

// Lookups share this module's packet queue with everything else the server
// sends, and agent-wow ends the session when that queue (64 packets) overflows.
// Logging in among hundreds of unknown NPCs, objects, and items would draw
// hundreds of replies in one burst, so only a few lookups await replies at once.
const maxInFlight = 8

// queryTimeout frees the slot of a lookup whose reply never came; tests shorten it.
var queryTimeout = 3 * time.Second

// want queues a lookup without blocking; dropped requests recur on the next sighting.
func (s *Service) want(q query) {
	if s.knownLocked(q.key) || s.queued[q.key] || time.Since(s.asked[q.key]) < queryRetry {
		return
	}
	select {
	case s.queries <- q:
		s.queued[q.key] = true
	default:
	}
}

// answeredLocked frees the slot of a lookup whose reply arrived.
func (s *Service) answeredLocked(k qkey) {
	if _, ok := s.inflight[k]; !ok {
		return
	}
	delete(s.inflight, k)
	select {
	case s.replied <- struct{}{}:
	default:
	}
}

func (s *Service) knownLocked(k qkey) (ok bool) {
	switch k.kind {
	case qName:
		_, ok = s.names[k.id]
	case qCreature:
		_, ok = s.creatures[uint32(k.id)]
	case qGameObject:
		_, ok = s.gobjects[uint32(k.id)]
	case qItem:
		_, ok = s.items[uint32(k.id)]
	}
	return ok
}

// querier sends lookups outside packet handlers: at most once per key per retry
// window, and never more than maxInFlight awaiting replies.
func (s *Service) querier(ctx context.Context) {
	defer s.wg.Done()
	for s.waitForSlot(ctx) {
		var q query
		select {
		case <-ctx.Done():
			return
		case q = <-s.queries:
		}
		s.mu.Lock()
		delete(s.queued, q.key)
		skip := s.knownLocked(q.key) || time.Since(s.asked[q.key]) < queryRetry
		if !skip {
			now := time.Now()
			s.asked[q.key], s.inflight[q.key] = now, now
		}
		s.mu.Unlock()
		if skip {
			continue
		}
		op, payload := q.packet()
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := s.session.SendPacket(cctx, &modv1.SendPacketRequest{Opcode: op, Payload: payload})
		cancel()
		if err != nil {
			s.mu.Lock()
			delete(s.asked, q.key)
			delete(s.inflight, q.key)
			s.mu.Unlock()
		}
	}
}

// waitForSlot blocks until fewer than maxInFlight lookups await replies,
// writing off replies older than queryTimeout.
func (s *Service) waitForSlot(ctx context.Context) bool {
	for {
		s.mu.Lock()
		for k, at := range s.inflight {
			if time.Since(at) > queryTimeout {
				delete(s.inflight, k)
			}
		}
		free := len(s.inflight) < maxInFlight
		s.mu.Unlock()
		if free {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-s.replied:
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *Service) movementState(ctx context.Context) *movementv1.MovementState {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var st movementv1.MovementState
	if err := kit.Call(ctx, s.session, "movement", "state", &emptypb.Empty{}, &st); err != nil {
		return nil
	}
	return &st
}
