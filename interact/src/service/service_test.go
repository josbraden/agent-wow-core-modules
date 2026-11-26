package service

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	interactv1 "agentwow-core/interact/src/api/interactv1"
	kitv1 "agentwow-core/interact/src/api/kitv1"
	movementv1 "agentwow-core/interact/src/api/movementv1"
	worldv1 "agentwow-core/interact/src/api/worldv1"
	"agentwow-core/interact/src/kit"
	"agentwow-core/interact/src/kittest"
	"agentwow-core/interact/src/wow"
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
	giver  = uint64(0xF130000044000102)
	vendor = uint64(0xF13000004A000103)
	quest  = uint32(33)
)

// sim stands in for the world and movement modules.
type sim struct {
	mu      sync.Mutex
	pos     wow.Vec3
	objects map[uint64]*worldv1.Entity
	self    *worldv1.Self
	inv     *worldv1.Inventory
	items   map[uint32]*worldv1.Item
	moves   int
}

func (sm *sim) put(e *worldv1.Entity) {
	sm.mu.Lock()
	sm.objects[e.Guid] = e
	sm.mu.Unlock()
}

func setup(t *testing.T) (*Service, *kit.FakeSession, *sim) {
	t.Helper()
	fake := kit.NewFakeSession()
	sm := &sim{pos: wow.Vec3{X: 100, Y: 100, Z: 10}, objects: map[uint64]*worldv1.Entity{}, self: &worldv1.Self{Guid: me},
		inv: &worldv1.Inventory{}, items: map[uint32]*worldv1.Item{2589: {Entry: 2589, Name: "Linen Cloth", SellPrice: 13}}}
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
		e := sm.objects[req.Guid]
		if e == nil {
			return nil
		}
		e = proto.Clone(e).(*worldv1.Entity)
		e.Distance = sm.pos.Dist(wow.Vec3{X: e.X, Y: e.Y, Z: e.Z})
		return e
	})
	handle("world", "self", func(*anypb.Any) proto.Message { return proto.Clone(sm.self) })
	handle("world", "inventory", func(*anypb.Any) proto.Message { return proto.Clone(sm.inv) })
	handle("world", "item_info", func(a *anypb.Any) proto.Message {
		var req worldv1.ItemInfoRequest
		a.UnmarshalTo(&req)
		resp := &worldv1.ItemInfoResponse{}
		for _, e := range req.Entries {
			if it := sm.items[e]; it != nil {
				resp.Items = append(resp.Items, it)
			} else {
				resp.Pending = append(resp.Pending, e)
			}
		}
		return resp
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
	w := wow.NewWriter(128)
	f(w)
	return w.Bytes()
}

// sent waits for the nth packet (from 1) with opcode op and returns a reader over it.
func sent(t *testing.T, fake *kit.FakeSession, op uint32, n int) *wow.Reader {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		seen := 0
		for _, p := range fake.Sent() {
			if p.Opcode == op {
				if seen++; seen == n {
					return wow.NewReader(p.Payload)
				}
			}
		}
	}
	t.Fatalf("%s #%d was not sent", wow.OpName(op), n)
	return nil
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
	m := map[string]string{}
	for alias, method := range map[string]string{"loot": "Loot", "talk": "Talk", "dialog": "GetDialog", "select": "Select",
		"accept_quest": "AcceptQuest", "turn_in": "TurnIn", "quest_givers": "QuestGivers", "quest_log": "QuestLog", "vendor": "Vendor",
		"sell": "Sell", "buy": "Buy", "repair": "Repair", "use": "Use", "job": "GetJob", "wait": "Wait", "cancel": "Cancel", "events": "Events"} {
		m[alias] = "/agentwow.interact.v1.Interact/" + method
	}
	kittest.CheckManifest(t, kittest.Module{Dir: "../..", Name: "interact", Requires: []string{"movement", "world"},
		File: interactv1.File_interact_proto, RPC: m, Packet: interactv1.Interact_OnPacket_FullMethodName})
}

func TestLootTakesMoneyAndItems(t *testing.T) {
	s, fake, sm := setup(t)
	sm.put(&worldv1.Entity{Guid: kobold, Kind: "creature", Name: "Kobold Vermin", X: 110, Y: 100, Z: 10, Dead: true, Lootable: true})
	job, err := s.Loot(t.Context(), &interactv1.TargetRequest{Guid: kobold})
	if err != nil {
		t.Fatal(err)
	}
	if sent(t, fake, wow.CMSG_LOOT, 1).U64() != kobold {
		t.Fatal("CMSG_LOOT target")
	}
	feed(t, s, wow.SMSG_LOOT_RESPONSE, build(func(w *wow.Writer) {
		w.U64(kobold)
		w.U8(1)
		w.U32(37)
		w.U8(2)
		for _, it := range [][3]uint32{{0, 2589, 2}, {1, 117, 1}} {
			w.U8(uint8(it[0]))
			w.U32(it[1])
			w.U32(it[2])
			w.Raw(make([]byte, 12))
			w.U8(0)
		}
	}))
	sent(t, fake, wow.CMSG_LOOT_MONEY, 1)
	feed(t, s, wow.SMSG_LOOT_CLEAR_MONEY, nil)
	if sent(t, fake, wow.CMSG_AUTOSTORE_LOOT_ITEM, 1).U8() != 0 {
		t.Fatal("first loot slot")
	}
	feed(t, s, wow.SMSG_LOOT_REMOVED, []byte{0})
	if sent(t, fake, wow.CMSG_AUTOSTORE_LOOT_ITEM, 2).U8() != 1 {
		t.Fatal("second loot slot")
	}
	feed(t, s, wow.SMSG_INVENTORY_CHANGE_FAILURE, build(func(w *wow.Writer) { w.U8(4); w.U64(0); w.U64(0); w.U8(0) }))
	j := waitJob(t, s, job.Id)
	if j.State != kit.StateSucceeded || j.Result["money"] != "37" || j.Result["items"] != "2x Linen Cloth (2589)" || !strings.Contains(j.Result["problems"], "117: bag_full") {
		t.Fatalf("loot job %v", j)
	}
	if sent(t, fake, wow.CMSG_LOOT_RELEASE, 1).U64() != kobold || sm.moves != 1 {
		t.Fatal("loot must approach once and release the corpse")
	}
	job, _ = s.Loot(t.Context(), &interactv1.TargetRequest{Guid: kobold})
	sent(t, fake, wow.CMSG_LOOT, 2)
	feed(t, s, wow.SMSG_LOOT_RESPONSE, build(func(w *wow.Writer) { w.U64(kobold); w.U8(0); w.U8(4) }))
	if j := waitJob(t, s, job.Id); j.State != kit.StateFailed || !strings.Contains(j.Error, "too_far") {
		t.Fatalf("refused loot %v", j)
	}
}

func TestQuestAcceptAndTurnIn(t *testing.T) {
	s, fake, sm := setup(t)
	sm.put(&worldv1.Entity{Guid: giver, Kind: "creature", Name: "Marshal Dughan", X: 102, Y: 100, Z: 10, Roles: []string{"gossip", "quest_giver"}})
	sm.items[10] = &worldv1.Item{Entry: 10, Name: "Cloak", SellPrice: 5}
	sm.items[11] = &worldv1.Item{Entry: 11, Name: "Boots", SellPrice: 9}
	job, _ := s.AcceptQuest(t.Context(), &interactv1.QuestAction{Npc: giver, QuestId: quest})
	if r := sent(t, fake, wow.CMSG_QUESTGIVER_QUERY_QUEST, 1); r.U64() != giver || r.U32() != quest || r.U8() != 1 || r.Len() != 0 {
		t.Fatal("CMSG_QUESTGIVER_QUERY_QUEST layout")
	}
	feed(t, s, wow.SMSG_QUESTGIVER_QUEST_DETAILS, build(func(w *wow.Writer) {
		w.U64(giver)
		w.U64(0)
		w.U32(quest)
		w.CString("Wolves Across the Border")
		w.CString("Kill the wolves.")
		w.CString("Kill 8 Prowlers.")
		w.U8(0)
		w.U32(0)
		w.U32(0)
		w.U8(0)
	}))
	if r := sent(t, fake, wow.CMSG_QUESTGIVER_ACCEPT_QUEST, 1); r.U64() != giver || r.U32() != quest || r.U32() != 0 || r.Len() != 0 {
		t.Fatal("CMSG_QUESTGIVER_ACCEPT_QUEST layout")
	}
	sm.mu.Lock()
	sm.self.Quests = []*worldv1.QuestLogEntry{{QuestId: quest, Counts: []uint32{3, 0, 0, 0}}}
	sm.mu.Unlock()
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded || j.Result["title"] != "Wolves Across the Border" {
		t.Fatalf("accept job %v", j)
	}
	if log, _ := s.QuestLog(t.Context(), &emptypb.Empty{}); len(log.Quests) != 1 || log.Quests[0].Objectives != "Kill 8 Prowlers." || log.Quests[0].Counts[0] != 3 {
		t.Fatalf("quest log %v", log)
	}
	job, _ = s.TurnIn(t.Context(), &interactv1.QuestAction{Npc: giver, QuestId: quest})
	if r := sent(t, fake, wow.CMSG_QUESTGIVER_COMPLETE_QUEST, 1); r.U64() != giver || r.U32() != quest || r.Len() != 0 {
		t.Fatal("CMSG_QUESTGIVER_COMPLETE_QUEST layout")
	}
	feed(t, s, wow.SMSG_QUESTGIVER_REQUEST_ITEMS, build(func(w *wow.Writer) {
		w.U64(giver)
		w.U32(quest)
		w.CString("Wolves Across the Border")
		w.CString("Did you do it?")
		w.Raw(make([]byte, 20))
		w.U32(0) // required money
		w.U32(0) // required items
		for _, v := range []uint32{3, 4, 8, 16} {
			w.U32(v)
		}
	}))
	sent(t, fake, wow.CMSG_QUESTGIVER_REQUEST_REWARD, 1)
	feed(t, s, wow.SMSG_QUESTGIVER_OFFER_REWARD, build(func(w *wow.Writer) {
		w.U64(giver)
		w.U32(quest)
		w.CString("Wolves Across the Border")
		w.CString("Well done.")
		w.U8(0)
		w.U32(0)
		w.U32(0)
		w.U32(0) // emotes
		w.U32(2)
		for _, e := range []uint32{10, 11} {
			w.U32(e)
			w.U32(1)
			w.U32(0)
		}
		w.U32(0)
		w.U32(50)
		w.U32(250)
	}))
	if r := sent(t, fake, wow.CMSG_QUESTGIVER_CHOOSE_REWARD, 1); r.U64() != giver || r.U32() != quest || r.U32() != 1 {
		t.Fatal("turn-in should pick choice 1, which sells for the most")
	}
	feed(t, s, wow.SMSG_QUESTGIVER_QUEST_COMPLETE, build(func(w *wow.Writer) {
		for _, v := range []uint32{quest, 250, 50, 0, 0, 0, 0} {
			w.U32(v)
		}
	}))
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded || j.Result["xp"] != "250" || j.Result["reward"] != "11" {
		t.Fatalf("turn-in job %v", j)
	}
	if !hasEvent(t, s, "quest_completed", "quest 33") {
		t.Fatal("expected a quest_completed event")
	}
	job, _ = s.AcceptQuest(t.Context(), &interactv1.QuestAction{Npc: giver, QuestId: 34})
	sent(t, fake, wow.CMSG_QUESTGIVER_QUERY_QUEST, 2)
	feed(t, s, wow.SMSG_QUESTGIVER_QUEST_INVALID, build(func(w *wow.Writer) { w.U32(7) }))
	if j := waitJob(t, s, job.Id); j.State != kit.StateFailed || !strings.Contains(j.Error, "quest_already_done") {
		t.Fatalf("refused quest %v", j)
	}
}

func TestTalkSelectAndQuestGivers(t *testing.T) {
	s, fake, sm := setup(t)
	sm.put(&worldv1.Entity{Guid: giver, Kind: "creature", Name: "Marshal Dughan", X: 102, Y: 100, Z: 10, Roles: []string{"gossip", "quest_giver"}})
	job, _ := s.Talk(t.Context(), &interactv1.TargetRequest{Guid: giver})
	if sent(t, fake, wow.CMSG_GOSSIP_HELLO, 1).U64() != giver {
		t.Fatal("gossip hello target")
	}
	feed(t, s, wow.SMSG_GOSSIP_MESSAGE, build(func(w *wow.Writer) {
		w.U64(giver)
		w.U32(42)
		w.U32(1)
		w.U32(2)
		for i, text := range []string{"I want to browse your goods.", "Make this inn your home."} {
			w.U32(uint32(i))
			w.U8(0)
			w.U8(0)
			w.U32(0)
			w.CString(text)
			w.CString("")
		}
		w.U32(1)
		w.U32(quest)
		w.U32(2)
		w.I32(5)
		w.U32(0)
		w.U8(0)
		w.CString("Wolves Across the Border")
	}))
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded || j.Result["kind"] != "gossip" {
		t.Fatalf("talk job %v", j)
	}
	if d, _ := s.GetDialog(t.Context(), &emptypb.Empty{}); d.Kind != "gossip" || len(d.Options) != 2 || d.Options[1].Text != "Make this inn your home." || d.Quests[0].Title != "Wolves Across the Border" {
		t.Fatalf("dialog %v", d)
	}
	picked := make(chan *interactv1.Dialog, 1)
	go func() {
		d, _ := s.Select(t.Context(), &interactv1.SelectRequest{Index: 1})
		picked <- d
	}()
	if r := sent(t, fake, wow.CMSG_GOSSIP_SELECT_OPTION, 1); r.U64() != giver || r.U32() != 42 || r.U32() != 1 || r.Len() != 0 {
		t.Fatal("CMSG_GOSSIP_SELECT_OPTION layout")
	}
	feed(t, s, wow.SMSG_GOSSIP_COMPLETE, nil)
	if d := <-picked; d.GetKind() != "none" {
		t.Fatalf("after select %v", d)
	}
	if _, err := s.Select(t.Context(), &interactv1.SelectRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("select needs an open gossip menu")
	}
	givers := make(chan *interactv1.QuestGiversResponse, 1)
	go func() {
		q, _ := s.QuestGivers(t.Context(), &emptypb.Empty{})
		givers <- q
	}()
	sent(t, fake, wow.CMSG_QUESTGIVER_STATUS_MULTIPLE_QUERY, 1)
	feed(t, s, wow.SMSG_QUESTGIVER_STATUS_MULTIPLE, build(func(w *wow.Writer) { w.U32(2); w.U64(giver); w.U8(8); w.U64(999); w.U8(0) }))
	if q := <-givers; len(q.GetQuestGivers()) != 1 || q.QuestGivers[0].Status != "available" || q.QuestGivers[0].Name != "Marshal Dughan" {
		t.Fatalf("quest givers %v", q)
	}
}

func TestVendorSellBuyAndRepair(t *testing.T) {
	s, fake, sm := setup(t)
	sm.put(&worldv1.Entity{Guid: vendor, Kind: "creature", Name: "Brog Hamfist", X: 101, Y: 100, Z: 10, Roles: []string{"vendor", "repair"}})
	sm.inv = &worldv1.Inventory{Money: 100, Items: []*worldv1.Item{
		{Guid: 501, Entry: 100, Name: "Broken Fang", Quality: "poor", SellPrice: 5, Count: 3},
		{Guid: 502, Entry: 117, Name: "Tough Jerky", Quality: "common", SellPrice: 1, Count: 4},
		{Guid: 503, Entry: 25, Name: "Worn Shortsword", Quality: "poor", SellPrice: 7, Count: 1, Equipped: true}}}
	sm.self.Money = 115
	job, _ := s.Sell(t.Context(), &interactv1.VendorRequest{Npc: vendor, Junk: true})
	if r := sent(t, fake, wow.CMSG_SELL_ITEM, 1); r.U64() != vendor || r.U64() != 501 || r.U32() != 3 || r.Len() != 0 {
		t.Fatal("CMSG_SELL_ITEM layout")
	}
	if j := waitJob(t, s, job.Id); j.Result["sold"] != "1" || j.Result["copper"] != "15" || fake.Count(wow.CMSG_SELL_ITEM) != 1 {
		t.Fatalf("sell junk %v", j)
	}
	listing := build(func(w *wow.Writer) {
		w.U64(vendor)
		w.U8(1)
		for _, v := range []uint32{1, 159, 0, 0xFFFFFFFF, 25, 0, 5, 0} {
			w.U32(v)
		}
	})
	job, _ = s.Buy(t.Context(), &interactv1.VendorRequest{Npc: vendor, ItemId: 159, Count: 2})
	sent(t, fake, wow.CMSG_LIST_INVENTORY, 1)
	feed(t, s, wow.SMSG_LIST_INVENTORY, listing)
	if r := sent(t, fake, wow.CMSG_BUY_ITEM, 1); r.U64() != vendor || r.U32() != 159 || r.U32() != 1 || r.U32() != 2 || r.U8() != 0 || r.Len() != 0 {
		t.Fatal("CMSG_BUY_ITEM layout")
	}
	feed(t, s, wow.SMSG_BUY_ITEM, build(func(w *wow.Writer) { w.U64(vendor); w.U32(1); w.I32(-1); w.U32(2) }))
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded || j.Result["items"] != "10" || j.Result["copper"] != "50" {
		t.Fatalf("buy job %v", j)
	}
	job, _ = s.Buy(t.Context(), &interactv1.VendorRequest{Npc: vendor, ItemId: 159})
	sent(t, fake, wow.CMSG_LIST_INVENTORY, 2)
	feed(t, s, wow.SMSG_LIST_INVENTORY, listing)
	sent(t, fake, wow.CMSG_BUY_ITEM, 2)
	feed(t, s, wow.SMSG_BUY_FAILED, build(func(w *wow.Writer) { w.U64(vendor); w.U32(159); w.U8(2) }))
	if j := waitJob(t, s, job.Id); j.State != kit.StateFailed || !strings.Contains(j.Error, "not_enought_money") {
		t.Fatalf("failed buy %v", j)
	}
	job, _ = s.Repair(t.Context(), &interactv1.TargetRequest{Guid: vendor})
	if r := sent(t, fake, wow.CMSG_REPAIR_ITEM, 1); r.U64() != vendor || r.U64() != 0 || r.U8() != 0 || r.Len() != 0 {
		t.Fatal("CMSG_REPAIR_ITEM layout")
	}
	if j := waitJob(t, s, job.Id); j.State != kit.StateSucceeded {
		t.Fatalf("repair %v", j)
	}
	if _, err := s.Sell(t.Context(), &interactv1.VendorRequest{Npc: vendor}); status.Code(err) != codes.InvalidArgument {
		t.Fatal("sell needs items or junk")
	}
}

func TestMalformedPacketsAreContained(t *testing.T) {
	s, _, _ := setup(t)
	for _, op := range []uint32{wow.SMSG_GOSSIP_MESSAGE, wow.SMSG_QUESTGIVER_QUEST_LIST, wow.SMSG_QUESTGIVER_QUEST_DETAILS,
		wow.SMSG_QUESTGIVER_REQUEST_ITEMS, wow.SMSG_QUESTGIVER_OFFER_REWARD, wow.SMSG_QUESTGIVER_QUEST_COMPLETE, wow.SMSG_QUESTUPDATE_ADD_KILL,
		wow.SMSG_QUESTGIVER_STATUS_MULTIPLE, wow.SMSG_LIST_INVENTORY, wow.SMSG_LOOT_RESPONSE, wow.SMSG_ITEM_PUSH_RESULT,
		wow.SMSG_SELL_ITEM, wow.SMSG_BUY_FAILED, wow.SMSG_INVENTORY_CHANGE_FAILURE} {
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
