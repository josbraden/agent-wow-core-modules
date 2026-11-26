package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	kitv1 "agentwow-core/world/src/api/kitv1"
	movementv1 "agentwow-core/world/src/api/movementv1"
	worldv1 "agentwow-core/world/src/api/worldv1"
	"agentwow-core/world/src/kit"
	"agentwow-core/world/src/kittest"
	"agentwow-core/world/src/wow"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	me     = uint64(42)
	bob    = uint64(77)
	kobold = uint64(0xF130000006000101)
	vendor = uint64(0xF130000044000102)
	chest  = uint64(0xF110000CE4000103)
)

func setup(t *testing.T) (*Service, *kit.FakeSession) {
	t.Helper()
	fake := kit.NewFakeSession()
	fake.Handle("movement", "state", func(context.Context, *anypb.Any) (proto.Message, error) {
		return &movementv1.MovementState{Ready: true, X: 100, Y: 100, Z: 10, Phase: "idle"}, nil
	})
	s := New(t.Context(), fake, kit.Identity{CharacterGUID: me, CharacterName: "Arlen"})
	t.Cleanup(s.Close)
	return s, fake
}

func feed(t *testing.T, s *Service, op uint32, payload []byte) {
	t.Helper()
	if _, err := s.OnPacket(t.Context(), &modv1.WorldPacket{Opcode: op, Payload: payload}); err != nil {
		t.Fatalf("OnPacket(%s): %v", wow.OpName(op), err)
	}
}

func update(t *testing.T, s *Service, b *wow.UpdateBuilder) {
	t.Helper()
	feed(t, s, wow.SMSG_UPDATE_OBJECT, b.Bytes())
}

func unit(entry, level, health, faction uint32) map[uint16]uint32 {
	return map[uint16]uint32{wow.ObjectFieldEntry: entry, wow.UnitFieldLevel: level, wow.UnitFieldHealth: health,
		wow.UnitFieldMaxHealth: health, wow.UnitFieldFactionTemplate: faction}
}

func at(x float32) wow.MovementInfo { return wow.MovementInfo{Pos: wow.Vec3{X: x, Y: 100, Z: 10}} }

func nearby(t *testing.T, s *Service, req *worldv1.NearbyRequest) *worldv1.NearbyResponse {
	t.Helper()
	r, err := s.Nearby(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return r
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

// sent waits for a packet with opcode op whose payload satisfies ok.
func sent(fake *kit.FakeSession, op uint32, ok func(*wow.Reader) bool) bool {
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		for _, p := range fake.Sent() {
			if p.Opcode == op && ok(wow.NewReader(p.Payload)) {
				return true
			}
		}
	}
	return false
}

func TestManifest(t *testing.T) {
	kittest.CheckManifest(t, kittest.Module{Dir: "../..", Name: "world", Requires: []string{"movement"}, File: worldv1.File_world_proto,
		RPC: map[string]string{
			"self": worldv1.World_GetSelf_FullMethodName, "nearby": worldv1.World_Nearby_FullMethodName,
			"object": worldv1.World_GetObject_FullMethodName, "inventory": worldv1.World_GetInventory_FullMethodName,
			"item_info": worldv1.World_ItemInfo_FullMethodName, "events": worldv1.World_Events_FullMethodName,
		},
		Packet: worldv1.World_OnPacket_FullMethodName})
}

func TestTracksObjectsAndAnswersQueries(t *testing.T) {
	s, fake := setup(t)
	self := map[uint16]uint32{wow.UnitFieldBytes0: 1 | 1<<8 | 1<<24, wow.UnitFieldPower1 + 1: 250, wow.UnitFieldMaxPower1 + 1: 1000,
		wow.UnitFieldLevel: 5, wow.UnitFieldHealth: 100, wow.UnitFieldMaxHealth: 120, wow.UnitFieldFactionTemplate: 1,
		wow.PlayerXP: 300, wow.PlayerNextLevelXP: 2000, wow.PlayerFieldCoinage: 12345,
		wow.PlayerQuestLog1_1: 33, wow.PlayerQuestLog1_1 + 1: 1, wow.PlayerQuestLog1_1 + 2: 3 | 7<<16}
	npc := unit(68, 30, 1000, 11)
	npc[wow.UnitNPCFlags] = wow.NPCVendor | wow.NPCGossip
	update(t, s, wow.NewUpdate().
		CreateLiving(me, wow.TypePlayer, true, at(100), wow.DefaultSpeeds, self).
		CreateLiving(kobold, wow.TypeUnit, false, at(110), wow.DefaultSpeeds, unit(6, 2, 30, 14)).
		CreateLiving(vendor, wow.TypeUnit, false, at(120), wow.DefaultSpeeds, npc).
		CreateObject(chest, wow.TypeGameObject, wow.Vec3{X: 105, Y: 100, Z: 10}, 0, map[uint16]uint32{wow.ObjectFieldEntry: 3300, wow.GameObjectBytes1: 3 << 8}))
	if !sent(fake, wow.CMSG_CREATURE_QUERY, func(r *wow.Reader) bool { return r.U32() == 6 && r.U64() == kobold }) ||
		!sent(fake, wow.CMSG_GAMEOBJECT_QUERY, func(r *wow.Reader) bool { return r.U32() == 3300 }) {
		t.Fatal("unknown entries must be looked up")
	}
	feed(t, s, wow.SMSG_CREATURE_QUERY_RESPONSE, wow.BuildCreatureResponse(wow.CreatureInfo{Entry: 6, Name: "Kobold Vermin", Type: 7}))
	feed(t, s, wow.SMSG_CREATURE_QUERY_RESPONSE, wow.BuildCreatureResponse(wow.CreatureInfo{Entry: 68, Name: "Brog Hamfist", Title: "General Supplies", Type: 7}))
	feed(t, s, wow.SMSG_GAMEOBJECT_QUERY_RESPONSE, wow.BuildGameObjectResponse(wow.GameObjectInfo{Entry: 3300, Type: 3, Name: "Battered Chest"}))
	all := nearby(t, s, &worldv1.NearbyRequest{})
	if len(all.Entities) != 3 || all.Entities[0].Guid != chest || all.Entities[1].Guid != kobold || all.Entities[2].Guid != vendor {
		t.Fatalf("nearby order %v", all.Entities)
	}
	if k := all.Entities[1]; k.Name != "Kobold Vermin" || k.Reaction != "hostile" || !k.Attackable || k.Distance != 10 || k.CreatureType != "humanoid" || k.Level != 2 {
		t.Fatalf("kobold %v", k)
	}
	if v := all.Entities[2]; v.Reaction != "friendly" || v.Attackable || !slices.Contains(v.Roles, "vendor") || v.Title != "General Supplies" {
		t.Fatalf("vendor %v", v)
	}
	if c := all.Entities[0]; c.Name != "Battered Chest" || c.ObjectType != "chest" || c.Kind != "gameobject" {
		t.Fatalf("chest %v", c)
	}
	for _, c := range []struct {
		req  *worldv1.NearbyRequest
		want uint64
	}{{&worldv1.NearbyRequest{Hostile: true}, kobold}, {&worldv1.NearbyRequest{Role: "vendor"}, vendor},
		{&worldv1.NearbyRequest{Name: "KOBOLD"}, kobold}, {&worldv1.NearbyRequest{Kind: "gameobject"}, chest},
		{&worldv1.NearbyRequest{Radius: 7}, chest}, {&worldv1.NearbyRequest{Limit: 1}, chest}} {
		if got := nearby(t, s, c.req); len(got.Entities) != 1 || got.Entities[0].Guid != c.want {
			t.Errorf("filter %v -> %v", c.req, got.Entities)
		}
	}
	feed(t, s, wow.SMSG_MONSTER_MOVE, wow.BuildMonsterMove(kobold, wow.Vec3{X: 110, Y: 100, Z: 10}, wow.Vec3{X: 130, Y: 100, Z: 10}, 1000))
	time.Sleep(500 * time.Millisecond)
	if o, err := s.GetObject(t.Context(), &worldv1.ObjectRequest{Guid: kobold}); err != nil || !o.Moving || o.X < 116 || o.X > 125 {
		t.Fatalf("mid-path %v %v", o, err)
	}
	target := map[uint16]uint32{}
	wow.PutGUID(target, wow.UnitFieldTarget, me)
	update(t, s, wow.NewUpdate().Values(kobold, target))
	if !hasEvent(t, s, "targeted", "Kobold Vermin (level 2, hostile)") {
		t.Fatal("expected a targeted event")
	}
	st, err := s.GetSelf(t.Context(), &emptypb.Empty{})
	if err != nil || st.Level != 5 || st.PowerType != "rage" || st.Power != 25 || st.MaxPower != 100 || st.Money != 12345 ||
		st.Race != "human" || st.Class != "warrior" || st.X != 100 || st.MovementPhase != "idle" || st.Name != "Arlen" {
		t.Fatalf("self %v %v", st, err)
	}
	if q := st.Quests; len(q) != 1 || q[0].QuestId != 33 || !q[0].Complete || q[0].Counts[0] != 3 || q[0].Counts[1] != 7 {
		t.Fatalf("quest log %v", q)
	}
	update(t, s, wow.NewUpdate().Values(me, map[uint16]uint32{wow.UnitFieldHealth: 0, wow.PlayerFieldCoinage: 12000}))
	update(t, s, wow.NewUpdate().Values(me, map[uint16]uint32{wow.UnitFieldHealth: 1, wow.PlayerFlags: wow.PlayerFlagGhost}))
	if !hasEvent(t, s, "died", "") || !hasEvent(t, s, "spirit_released", "") || !hasEvent(t, s, "money_changed", "-345") {
		t.Fatal("expected died, spirit_released, and money_changed events")
	}
	w := wow.NewWriter(9)
	w.U64(kobold)
	w.U8(1)
	feed(t, s, wow.SMSG_DESTROY_OBJECT, w.Bytes())
	if _, err := s.GetObject(t.Context(), &worldv1.ObjectRequest{Guid: kobold}); status.Code(err) != codes.NotFound {
		t.Fatalf("destroyed object: %v", err)
	}
}

func TestPlayersInventoryAndMapChanges(t *testing.T) {
	s, fake := setup(t)
	sword, bag, jerky, linen := uint64(0x4000000000000010), uint64(0x4000000000000011), uint64(0x4000000000000012), uint64(0x4000000000000013)
	self := map[uint16]uint32{wow.UnitFieldFactionTemplate: 1, wow.PlayerFieldCoinage: 50}
	wow.PutGUID(self, wow.PlayerFieldInvSlotHead+2*15, sword)
	wow.PutGUID(self, wow.PlayerFieldInvSlotHead+2*19, bag)
	wow.PutGUID(self, wow.PlayerFieldInvSlotHead+2*23, jerky)
	bagF := map[uint16]uint32{wow.ObjectFieldEntry: 4496, wow.ContainerFieldNumSlots: 6}
	wow.PutGUID(bagF, wow.ContainerFieldSlot1+2*2, linen)
	update(t, s, wow.NewUpdate().
		CreateLiving(me, wow.TypePlayer, true, at(100), wow.DefaultSpeeds, self).
		CreateItem(sword, wow.TypeItem, map[uint16]uint32{wow.ObjectFieldEntry: 25, wow.ItemFieldDurability: 20, wow.ItemFieldMaxDurability: 25}).
		CreateItem(bag, wow.TypeContainer, bagF).
		CreateItem(jerky, wow.TypeItem, map[uint16]uint32{wow.ObjectFieldEntry: 117, wow.ItemFieldStackCount: 4}).
		CreateItem(linen, wow.TypeItem, map[uint16]uint32{wow.ObjectFieldEntry: 2589, wow.ItemFieldStackCount: 2}).
		CreateLiving(bob, wow.TypePlayer, false, at(130), wow.DefaultSpeeds, map[uint16]uint32{wow.UnitFieldFactionTemplate: 2,
			wow.UnitFieldBytes0: 2 | 1<<8, wow.UnitFieldLevel: 9, wow.UnitFieldHealth: 1, wow.UnitFieldMaxHealth: 1}))
	if !sent(fake, wow.CMSG_NAME_QUERY, func(r *wow.Reader) bool { return r.U64() == bob }) {
		t.Fatal("unknown players must be looked up")
	}
	feed(t, s, wow.SMSG_NAME_QUERY_RESPONSE, wow.BuildNameResponse(wow.NameInfo{GUID: bob, Name: "Grommash", Race: 2, Class: 1}))
	for _, it := range []wow.ItemInfo{{Entry: 25, Name: "Worn Shortsword", Quality: 1, SellPrice: 7}, {Entry: 4496, Name: "Small Brown Pouch", Quality: 1},
		{Entry: 117, Name: "Tough Jerky", Quality: 1, SellPrice: 1}, {Entry: 2589, Name: "Linen Cloth", Quality: 1, SellPrice: 13}} {
		feed(t, s, wow.SMSG_ITEM_QUERY_SINGLE_RESPONSE, wow.BuildItemResponse(it))
	}
	inv, err := s.GetInventory(t.Context(), &emptypb.Empty{})
	if err != nil || len(inv.Items) != 4 || inv.FreeSlots != 20 || inv.TotalSlots != 22 || inv.Money != 50 {
		t.Fatalf("inventory %v %v", inv, err)
	}
	got := map[string]*worldv1.Item{}
	for _, it := range inv.Items {
		got[it.Name] = it
	}
	if w := got["Worn Shortsword"]; w == nil || !w.Equipped || w.Slot != 15 || w.Durability != 20 || w.Quality != "common" {
		t.Fatalf("sword %v", w)
	}
	if j := got["Tough Jerky"]; j == nil || j.Count != 4 || j.Bag != wow.BagMain || j.Slot != 23 || j.Equipped {
		t.Fatalf("jerky %v", j)
	}
	if l := got["Linen Cloth"]; l == nil || l.Bag != 19 || l.Slot != 2 || l.SellPrice != 13 {
		t.Fatalf("linen %v", l)
	}
	p := nearby(t, s, &worldv1.NearbyRequest{Kind: "player"})
	if len(p.Entities) != 1 || p.Entities[0].Name != "Grommash" || p.Entities[0].Reaction != "hostile" || p.Entities[0].Race != "orc" || p.Entities[0].Attackable {
		t.Fatalf("players %v", p.Entities)
	}
	mv := wow.NewWriter(32)
	mv.PackedGUID(bob)
	(&wow.MovementInfo{Flags: wow.MoveForward, Pos: wow.Vec3{X: 140, Y: 100, Z: 10}}).Write(mv)
	feed(t, s, wow.MSG_MOVE_HEARTBEAT, mv.Bytes())
	if o, _ := s.GetObject(t.Context(), &worldv1.ObjectRequest{Guid: bob}); o.X != 140 || !o.Moving {
		t.Fatalf("player movement %v", o)
	}
	nw := wow.NewWriter(20)
	nw.U32(1)
	nw.Vec3(wow.Vec3{X: 1, Y: 2, Z: 3})
	nw.F32(0)
	feed(t, s, wow.SMSG_NEW_WORLD, nw.Bytes())
	if n := nearby(t, s, &worldv1.NearbyRequest{}); len(n.Entities) != 0 {
		t.Fatalf("objects survived a map change: %v", n.Entities)
	}
	info, _ := s.ItemInfo(t.Context(), &worldv1.ItemInfoRequest{Entries: []uint32{117, 999}})
	if len(info.Items) != 1 || info.Items[0].Name != "Tough Jerky" || len(info.Pending) != 1 || info.Pending[0] != 999 {
		t.Fatalf("item info %v", info)
	}
	if !sent(fake, wow.CMSG_ITEM_QUERY_SINGLE, func(r *wow.Reader) bool { return r.U32() == 999 }) {
		t.Fatal("pending items must be looked up")
	}
}

func TestMalformedPacketsAreContained(t *testing.T) {
	s, _ := setup(t)
	for _, op := range []uint32{wow.SMSG_UPDATE_OBJECT, wow.SMSG_COMPRESSED_UPDATE_OBJECT, wow.SMSG_DESTROY_OBJECT, wow.SMSG_MONSTER_MOVE,
		wow.SMSG_NAME_QUERY_RESPONSE, wow.SMSG_CREATURE_QUERY_RESPONSE, wow.SMSG_GAMEOBJECT_QUERY_RESPONSE, wow.SMSG_ITEM_QUERY_SINGLE_RESPONSE,
		wow.MSG_MOVE_HEARTBEAT, wow.SMSG_NEW_WORLD, wow.SMSG_LOGIN_VERIFY_WORLD} {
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

// A login among many unknown creatures must not draw more replies at once than
// agent-wow's 64-packet module queue can hold.
func TestLookupsNeverFloodTheQueue(t *testing.T) {
	old := queryTimeout
	queryTimeout = 300 * time.Millisecond
	t.Cleanup(func() { queryTimeout = old })
	s, fake := setup(t)
	b := wow.NewUpdate()
	for i := range 60 { // 60 creatures of 40 kinds, like a busy city
		b.CreateLiving(0xF130000000000000|uint64(i+1), wow.TypeUnit, false, at(100+float32(i)), wow.DefaultSpeeds, unit(uint32(1000+i%40), 10, 100, 12))
	}
	update(t, s, b)
	queried := func() map[uint32]int {
		m := map[uint32]int{}
		for _, p := range fake.Sent() {
			if p.Opcode == wow.CMSG_CREATURE_QUERY {
				m[wow.NewReader(p.Payload).U32()]++
			}
		}
		return m
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(queried()); n != maxInFlight {
		t.Fatalf("%d lookups went out before any reply; want %d", n, maxInFlight)
	}
	answered := map[uint32]bool{}
	for deadline := time.Now().Add(5 * time.Second); len(queried()) < 40 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for e := range queried() {
			if !answered[e] && e%2 == 0 { // odd entries never get a reply and must time out
				answered[e] = true
				feed(t, s, wow.SMSG_CREATURE_QUERY_RESPONSE, wow.BuildCreatureResponse(wow.CreatureInfo{Entry: e, Name: "npc"}))
			}
		}
	}
	q := queried()
	if len(q) != 40 {
		t.Fatalf("only %d of 40 creature kinds were looked up", len(q))
	}
	for e, n := range q {
		if n != 1 {
			t.Fatalf("entry %d was looked up %d times", e, n)
		}
	}
}
