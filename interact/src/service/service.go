// Package service implements the interact module: looting, NPC dialogs,
// quest accept and turn-in, vendors, and game objects.
package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	interactv1 "agentwow-core/interact/src/api/interactv1"
	kitv1 "agentwow-core/interact/src/api/kitv1"
	movementv1 "agentwow-core/interact/src/api/movementv1"
	worldv1 "agentwow-core/interact/src/api/worldv1"
	"agentwow-core/interact/src/kit"
	"agentwow-core/interact/src/wow"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	callTimeout = 3 * time.Second
	reply       = 3 * time.Second // how long the server gets to answer
	talkRange   = 3               // yards; AzerothCore allows 5.5 plus object sizes
	lootRange   = 2.5
)

type note struct {
	seq    uint64
	reason string
}

type done struct {
	seq       uint64
	xp, money uint32
}

type lootItem struct {
	slot, slotType uint8
	entry, count   uint32
}

type loot struct {
	seq                  uint64
	guid                 uint64
	err                  string
	money                uint32
	items                []lootItem
	removed              map[uint8]bool
	moneyTaken, released bool
}

// Service is the interact module.
type Service struct {
	interactv1.UnimplementedInteractServer
	session modv1.SessionClient
	self    uint64
	jobs    *kit.Jobs
	log     *kit.Log

	mu                                  sync.Mutex
	changed                             chan struct{}
	seq                                 uint64
	dialog                              *interactv1.Dialog
	dialogSeq, statusSeq, bought        uint64
	loot                                loot
	statuses                            map[uint64]uint8
	completed                           map[uint32]done
	quests                              map[uint32]*interactv1.QuestDetails
	invalid, invFail, sellFail, buyFail note
}

// New starts the interact module for the character self.
func New(ctx context.Context, session modv1.SessionClient, self uint64) *Service {
	return &Service{session: session, self: self, jobs: kit.NewJobs(ctx, "interact"), log: kit.NewLog(512),
		changed: make(chan struct{}), dialog: &interactv1.Dialog{Kind: "none"}, statuses: map[uint64]uint8{},
		completed: map[uint32]done{}, quests: map[uint32]*interactv1.QuestDetails{}}
}

// Close cancels any running job.
func (s *Service) Close() { s.jobs.Drain("module stopping", 2*time.Second) }

// ---- RPCs ----

func (s *Service) Loot(_ context.Context, req *interactv1.TargetRequest) (*kitv1.Job, error) {
	g := req.GetGuid()
	return s.start("loot", g, func(ctx context.Context, job *kit.Job) error { return s.lootJob(ctx, job, g) })
}

func (s *Service) Talk(_ context.Context, req *interactv1.TargetRequest) (*kitv1.Job, error) {
	g := req.GetGuid()
	return s.start("talk", g, func(ctx context.Context, job *kit.Job) error { return s.talkJob(ctx, job, g) })
}

func (s *Service) Vendor(_ context.Context, req *interactv1.TargetRequest) (*kitv1.Job, error) {
	g := req.GetGuid()
	return s.start("vendor", g, func(ctx context.Context, job *kit.Job) error {
		_, err := s.listVendor(ctx, job, g)
		return err
	})
}

func (s *Service) Repair(_ context.Context, req *interactv1.TargetRequest) (*kitv1.Job, error) {
	g := req.GetGuid()
	return s.start("repair", g, func(ctx context.Context, job *kit.Job) error { return s.repairJob(ctx, job, g) })
}

func (s *Service) Use(_ context.Context, req *interactv1.TargetRequest) (*kitv1.Job, error) {
	g := req.GetGuid()
	return s.start("use", g, func(ctx context.Context, job *kit.Job) error { return s.useJob(ctx, job, g) })
}

func (s *Service) AcceptQuest(_ context.Context, req *interactv1.QuestAction) (*kitv1.Job, error) {
	npc, quest := req.GetNpc(), req.GetQuestId()
	if quest == 0 {
		return nil, status.Error(codes.InvalidArgument, "quest_id is required")
	}
	return s.start("accept_quest", npc, func(ctx context.Context, job *kit.Job) error { return s.acceptJob(ctx, job, npc, quest) })
}

func (s *Service) TurnIn(_ context.Context, req *interactv1.QuestAction) (*kitv1.Job, error) {
	npc, quest := req.GetNpc(), req.GetQuestId()
	if quest == 0 {
		return nil, status.Error(codes.InvalidArgument, "quest_id is required")
	}
	var index *uint32
	if req.RewardIndex != nil {
		v := req.GetRewardIndex()
		index = &v
	}
	return s.start("turn_in", npc, func(ctx context.Context, job *kit.Job) error { return s.turnInJob(ctx, job, npc, quest, index) })
}

func (s *Service) Sell(_ context.Context, req *interactv1.VendorRequest) (*kitv1.Job, error) {
	if len(req.GetItems()) == 0 && !req.GetJunk() {
		return nil, status.Error(codes.InvalidArgument, "set items or junk")
	}
	r := proto.Clone(req).(*interactv1.VendorRequest)
	return s.start("sell", r.GetNpc(), func(ctx context.Context, job *kit.Job) error { return s.sellJob(ctx, job, r) })
}

func (s *Service) Buy(_ context.Context, req *interactv1.VendorRequest) (*kitv1.Job, error) {
	if req.GetItemId() == 0 || req.GetCount() > 255 {
		return nil, status.Error(codes.InvalidArgument, "item_id is required and count must be at most 255")
	}
	r := proto.Clone(req).(*interactv1.VendorRequest)
	return s.start("buy", r.GetNpc(), func(ctx context.Context, job *kit.Job) error { return s.buyJob(ctx, job, r) })
}

func (s *Service) GetDialog(ctx context.Context, _ *emptypb.Empty) (*interactv1.Dialog, error) {
	s.mu.Lock()
	d := proto.Clone(s.dialog).(*interactv1.Dialog)
	s.mu.Unlock()
	s.nameItems(ctx, d)
	return d, nil
}

func (s *Service) Select(ctx context.Context, req *interactv1.SelectRequest) (*interactv1.Dialog, error) {
	s.mu.Lock()
	d, mark := s.dialog, s.seq
	s.mu.Unlock()
	if d.GetKind() != "gossip" {
		return nil, status.Error(codes.FailedPrecondition, "no gossip menu is open; use talk first")
	}
	var opt *interactv1.GossipOption
	for _, o := range d.GetOptions() {
		if o.GetIndex() == req.GetIndex() {
			opt = o
		}
	}
	if opt == nil {
		return nil, status.Errorf(codes.InvalidArgument, "the menu has no option %d", req.GetIndex())
	}
	w := wow.NewWriter(32)
	w.U64(d.GetNpc())
	w.U32(d.GetMenuId())
	w.U32(req.GetIndex())
	if opt.GetCoded() {
		w.CString(req.GetCode())
	}
	if err := s.send(ctx, wow.CMSG_GOSSIP_SELECT_OPTION, w.Bytes()); err != nil {
		return nil, kit.Safe(err)
	}
	s.await(ctx, 2*time.Second, func() bool { return s.dialogSeq > mark })
	return s.GetDialog(ctx, &emptypb.Empty{})
}

func (s *Service) QuestGivers(ctx context.Context, _ *emptypb.Empty) (*interactv1.QuestGiversResponse, error) {
	mark := s.mark()
	if err := s.send(ctx, wow.CMSG_QUESTGIVER_STATUS_MULTIPLE_QUERY, nil); err != nil {
		return nil, kit.Safe(err)
	}
	s.await(ctx, 1500*time.Millisecond, func() bool { return s.statusSeq > mark })
	s.mu.Lock()
	all := maps.Clone(s.statuses)
	s.mu.Unlock()
	resp := &interactv1.QuestGiversResponse{}
	for g, st := range all {
		if st <= 1 { // none or unavailable
			continue
		}
		var e worldv1.Entity
		if s.call(ctx, "world", "object", &worldv1.ObjectRequest{Guid: g}, &e) != nil {
			continue
		}
		resp.QuestGivers = append(resp.QuestGivers, &interactv1.QuestGiver{Guid: g, Status: wow.QuestGiverStatusName(st),
			Name: e.GetName(), Distance: e.GetDistance(), X: e.GetX(), Y: e.GetY(), Z: e.GetZ()})
	}
	sort.Slice(resp.QuestGivers, func(i, j int) bool { return resp.QuestGivers[i].Distance < resp.QuestGivers[j].Distance })
	return resp, nil
}

func (s *Service) QuestLog(ctx context.Context, _ *emptypb.Empty) (*interactv1.QuestLogResponse, error) {
	var me worldv1.Self
	if err := s.call(ctx, "world", "self", &emptypb.Empty{}, &me); err != nil {
		return nil, err
	}
	resp := &interactv1.QuestLogResponse{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range me.GetQuests() {
		e := &interactv1.QuestLogEntry{QuestId: q.GetQuestId(), Complete: q.GetComplete(), Failed: q.GetFailed(), Counts: q.GetCounts()}
		if d := s.quests[q.GetQuestId()]; d != nil {
			e.Title, e.Objectives = d.GetTitle(), d.GetObjectives()
		}
		resp.Quests = append(resp.Quests, e)
	}
	return resp, nil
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

// OnPacket never fails: agent-wow ends the session when a packet handler errors.
func (s *Service) OnPacket(_ context.Context, p *modv1.WorldPacket) (out *emptypb.Empty, _ error) {
	out = &emptypb.Empty{}
	defer kit.Recover(s.log, "packet "+wow.OpName(p.GetOpcode()))
	if err := s.handle(p.GetOpcode(), p.GetPayload()); err != nil {
		s.log.Add("bad_packet", fmt.Sprintf("%s: %v", wow.OpName(p.GetOpcode()), err))
	}
	return out, nil
}

// ---- jobs ----

func (s *Service) lootJob(ctx context.Context, job *kit.Job, guid uint64) error {
	e, err := s.approach(ctx, job, guid, lootRange)
	if err != nil {
		return err
	}
	mark := s.mark()
	op := wow.CMSG_LOOT
	if e.GetKind() == "gameobject" {
		op = wow.CMSG_GAMEOBJ_USE
	}
	if err := s.send(ctx, op, u64(guid)); err != nil {
		return err
	}
	var l loot
	if !s.await(ctx, reply, func() bool {
		if s.loot.seq > mark && s.loot.guid == guid {
			l = s.loot.clone()
			return true
		}
		return false
	}) {
		return errors.New("no loot window opened")
	}
	if l.err != "" {
		return fmt.Errorf("cannot loot %s: %s", orName(e.GetName(), "the target"), l.err)
	}
	defer s.send(context.WithoutCancel(ctx), wow.CMSG_LOOT_RELEASE, u64(guid))
	if l.money > 0 {
		if s.send(ctx, wow.CMSG_LOOT_MONEY, nil) == nil && s.await(ctx, reply, func() bool { return s.loot.moneyTaken && s.loot.guid == guid }) {
			job.SetResult("money", u32s(l.money))
		}
	}
	got := map[uint32]uint32{}
	var problems []string
	for _, it := range l.items {
		if it.slotType != 0 && it.slotType != 4 { // roll, master looter, or locked
			problems = append(problems, fmt.Sprintf("item %d is not free to loot", it.entry))
			continue
		}
		mark := s.mark()
		if err := s.send(ctx, wow.CMSG_AUTOSTORE_LOOT_ITEM, []byte{it.slot}); err != nil {
			return err
		}
		fail := ""
		ok := s.await(ctx, reply, func() bool {
			if s.invFail.seq > mark {
				fail = s.invFail.reason
				return true
			}
			return s.loot.removed[it.slot]
		})
		switch {
		case fail != "":
			problems = append(problems, fmt.Sprintf("item %d: %s", it.entry, fail))
		case ok:
			got[it.entry] += it.count
		default:
			problems = append(problems, fmt.Sprintf("item %d: no answer", it.entry))
		}
	}
	names := s.itemInfo(ctx, slices.Collect(maps.Keys(got)))
	var parts []string
	for entry, n := range got {
		parts = append(parts, fmt.Sprintf("%dx %s (%d)", n, orName(names[entry].GetName(), "item"), entry))
	}
	sort.Strings(parts)
	job.SetResult("items", strings.Join(parts, ", "))
	if len(problems) > 0 {
		job.SetResult("problems", strings.Join(problems, "; "))
	}
	job.SetDetail("looted %d copper and %d item stacks from %s", l.money, len(got), orName(e.GetName(), "the target"))
	return nil
}

func (s *Service) talkJob(ctx context.Context, job *kit.Job, guid uint64) error {
	e, err := s.approach(ctx, job, guid, talkRange)
	if err != nil {
		return err
	}
	mark := s.mark()
	op := wow.CMSG_GOSSIP_HELLO
	switch roles := e.GetRoles(); {
	case e.GetKind() == "gameobject":
		op = wow.CMSG_GAMEOBJ_USE
	case slices.Contains(roles, "gossip"):
	case slices.Contains(roles, "quest_giver"):
		op = wow.CMSG_QUESTGIVER_HELLO
	case slices.Contains(roles, "vendor"):
		op = wow.CMSG_LIST_INVENTORY
	}
	if err := s.send(ctx, op, u64(guid)); err != nil {
		return err
	}
	var d *interactv1.Dialog
	if !s.await(ctx, reply, func() bool {
		if s.dialogSeq > mark {
			d = s.dialog
			return true
		}
		return false
	}) {
		return fmt.Errorf("%s did not open a dialog", orName(e.GetName(), "the target"))
	}
	job.SetResult("kind", d.GetKind())
	job.SetDetail("%s opened a %s dialog (%d options, %d quests); read it with interact.dialog",
		orName(e.GetName(), "the target"), d.GetKind(), len(d.GetOptions()), len(d.GetQuests()))
	return nil
}

func (s *Service) acceptJob(ctx context.Context, job *kit.Job, npc uint64, quest uint32) error {
	if s.inLog(ctx, quest) {
		job.SetDetail("quest %d is already in the quest log", quest)
		return nil
	}
	e, err := s.approach(ctx, job, npc, talkRange)
	if err != nil {
		return err
	}
	who := orName(e.GetName(), "the quest giver")
	mark := s.mark()
	w := wow.NewWriter(13)
	w.U64(npc)
	w.U32(quest)
	w.U8(1)
	if err := s.send(ctx, wow.CMSG_QUESTGIVER_QUERY_QUEST, w.Bytes()); err != nil {
		return err
	}
	var details *interactv1.QuestDetails
	refused := ""
	s.await(ctx, reply, func() bool {
		if s.invalid.seq > mark {
			refused = s.invalid.reason
			return true
		}
		if d := s.dialog; s.dialogSeq > mark && d.GetKind() == "quest_details" && d.GetDetails().GetQuestId() == quest {
			details = d.GetDetails()
			return true
		}
		return false
	})
	switch {
	case refused != "":
		return fmt.Errorf("%s refused: %s", who, refused)
	case details == nil:
		return fmt.Errorf("%s did not offer quest %d", who, quest)
	}
	mark = s.mark()
	w = wow.NewWriter(16)
	w.U64(npc)
	w.U32(quest)
	w.U32(0)
	if err := s.send(ctx, wow.CMSG_QUESTGIVER_ACCEPT_QUEST, w.Bytes()); err != nil {
		return err
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if s.await(ctx, 300*time.Millisecond, func() bool {
			if s.invalid.seq > mark {
				refused = s.invalid.reason
				return true
			}
			return false
		}) {
			return fmt.Errorf("cannot accept quest %d: %s", quest, refused)
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if s.inLog(ctx, quest) {
			job.SetResult("title", details.GetTitle())
			job.SetDetail("accepted %q: %s", details.GetTitle(), details.GetObjectives())
			return nil
		}
	}
	return fmt.Errorf("quest %d did not appear in the quest log", quest)
}

func (s *Service) turnInJob(ctx context.Context, job *kit.Job, npc uint64, quest uint32, index *uint32) error {
	e, err := s.approach(ctx, job, npc, talkRange)
	if err != nil {
		return err
	}
	who := orName(e.GetName(), "the quest giver")
	mark := s.mark()
	if err := s.send(ctx, wow.CMSG_QUESTGIVER_COMPLETE_QUEST, guidQuest(npc, quest)); err != nil {
		return err
	}
	d, finished, refused := s.awaitTurnIn(ctx, mark, npc, quest)
	switch {
	case refused != "":
		return fmt.Errorf("%s refused: %s", who, refused)
	case !finished && d == nil:
		return fmt.Errorf("%s did not respond; check that quest %d is in the log and this is its turn-in NPC", who, quest)
	}
	if !finished && d.GetKind() == "quest_progress" {
		if !d.GetProgress().GetCompletable() {
			return fmt.Errorf("quest %d is not complete yet: %s", quest, d.GetProgress().GetText())
		}
		mark = s.mark()
		if err := s.send(ctx, wow.CMSG_QUESTGIVER_REQUEST_REWARD, guidQuest(npc, quest)); err != nil {
			return err
		}
		if d, finished, refused = s.awaitTurnIn(ctx, mark, npc, quest); refused != "" {
			return fmt.Errorf("%s refused: %s", who, refused)
		}
		if !finished && d.GetKind() != "quest_reward" {
			return fmt.Errorf("%s did not offer the reward for quest %d", who, quest)
		}
	}
	if !finished {
		choices, pick := d.GetReward().GetChoices(), uint32(0)
		switch {
		case index != nil:
			if pick = *index; len(choices) > 0 && int(pick) >= len(choices) {
				return fmt.Errorf("reward_index %d is out of range: %d choices", pick, len(choices))
			}
		case len(choices) > 1:
			pick = s.bestChoice(ctx, choices)
		}
		if int(pick) < len(choices) {
			job.SetResult("reward", u32s(choices[pick].GetEntry()))
		}
		mark = s.mark()
		w := wow.NewWriter(16)
		w.U64(npc)
		w.U32(quest)
		w.U32(pick)
		if err := s.send(ctx, wow.CMSG_QUESTGIVER_CHOOSE_REWARD, w.Bytes()); err != nil {
			return err
		}
		if !s.await(ctx, 5*time.Second, func() bool {
			if s.invalid.seq > mark {
				refused = s.invalid.reason
				return true
			}
			c, ok := s.completed[quest]
			return ok && c.seq > mark
		}) {
			return errors.New("the server did not confirm the turn-in")
		}
		if refused != "" {
			return fmt.Errorf("%s refused: %s", who, refused)
		}
	}
	s.mu.Lock()
	c := s.completed[quest]
	s.mu.Unlock()
	job.SetResult("xp", u32s(c.xp))
	job.SetResult("money", u32s(c.money))
	job.SetDetail("turned in quest %d: +%d xp, +%d copper", quest, c.xp, c.money)
	return nil
}

// awaitTurnIn waits for the next step of turning in quest.
func (s *Service) awaitTurnIn(ctx context.Context, mark, npc uint64, quest uint32) (d *interactv1.Dialog, finished bool, refused string) {
	s.await(ctx, reply, func() bool {
		if c, ok := s.completed[quest]; ok && c.seq > mark {
			finished = true
			return true
		}
		if s.invalid.seq > mark {
			refused = s.invalid.reason
			return true
		}
		if dd := s.dialog; s.dialogSeq > mark && dd.GetNpc() == npc &&
			(dd.GetProgress().GetQuestId() == quest || dd.GetReward().GetQuestId() == quest) {
			d = dd
			return true
		}
		return false
	})
	return d, finished, refused
}

func (s *Service) listVendor(ctx context.Context, job *kit.Job, npc uint64) (*interactv1.Dialog, error) {
	e, err := s.approach(ctx, job, npc, talkRange)
	if err != nil {
		return nil, err
	}
	mark := s.mark()
	if err := s.send(ctx, wow.CMSG_LIST_INVENTORY, u64(npc)); err != nil {
		return nil, err
	}
	var d *interactv1.Dialog
	if !s.await(ctx, reply, func() bool {
		if s.dialogSeq > mark && s.dialog.GetKind() == "vendor" && s.dialog.GetNpc() == npc {
			d = s.dialog
			return true
		}
		return false
	}) {
		return nil, fmt.Errorf("%s did not show any wares", orName(e.GetName(), "the vendor"))
	}
	job.SetDetail("%s sells %d items; read them with interact.dialog", orName(e.GetName(), "the vendor"), len(d.GetVendor()))
	return d, nil
}

func (s *Service) sellJob(ctx context.Context, job *kit.Job, req *interactv1.VendorRequest) error {
	if _, err := s.approach(ctx, job, req.GetNpc(), talkRange); err != nil {
		return err
	}
	var inv worldv1.Inventory
	if err := s.call(ctx, "world", "inventory", &emptypb.Empty{}, &inv); err != nil {
		return err
	}
	want := map[uint64]bool{}
	for _, g := range req.GetItems() {
		want[g] = true
	}
	var sell []*worldv1.Item
	for _, it := range inv.GetItems() {
		junk := req.GetJunk() && it.GetQuality() == "poor" && it.GetSellPrice() > 0 && !it.GetEquipped()
		if want[it.GetGuid()] || junk {
			sell = append(sell, it)
			delete(want, it.GetGuid())
		}
	}
	if len(want) > 0 {
		return fmt.Errorf("%d requested items are not in the inventory", len(want))
	}
	sold := 0
	var problems []string
	for _, it := range sell {
		mark := s.mark()
		w := wow.NewWriter(20)
		w.U64(req.GetNpc())
		w.U64(it.GetGuid())
		w.U32(max(1, it.GetCount()))
		if err := s.send(ctx, wow.CMSG_SELL_ITEM, w.Bytes()); err != nil {
			return err
		}
		fail := "" // success has no reply; failures arrive quickly
		s.await(ctx, 400*time.Millisecond, func() bool {
			if s.sellFail.seq > mark {
				fail = s.sellFail.reason
				return true
			}
			return false
		})
		if fail != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", orName(it.GetName(), "item"), fail))
			continue
		}
		sold++
	}
	job.SetResult("sold", strconv.Itoa(sold))
	if len(problems) > 0 {
		job.SetResult("problems", strings.Join(problems, "; "))
	}
	if gained, ok := s.moneySince(ctx, inv.GetMoney()); ok {
		job.SetResult("copper", strconv.FormatInt(gained, 10))
	}
	job.SetDetail("sold %d items", sold)
	return nil
}

func (s *Service) buyJob(ctx context.Context, job *kit.Job, req *interactv1.VendorRequest) error {
	d, err := s.listVendor(ctx, job, req.GetNpc())
	if err != nil {
		return err
	}
	var item *interactv1.VendorItem
	for _, v := range d.GetVendor() {
		if v.GetEntry() == req.GetItemId() {
			item = v
		}
	}
	if item == nil {
		return fmt.Errorf("the vendor does not sell item %d", req.GetItemId())
	}
	count := max(1, req.GetCount())
	mark := s.mark()
	w := wow.NewWriter(21)
	w.U64(req.GetNpc())
	w.U32(item.GetEntry())
	w.U32(item.GetSlot())
	w.U32(count)
	w.U8(0)
	if err := s.send(ctx, wow.CMSG_BUY_ITEM, w.Bytes()); err != nil {
		return err
	}
	fail := ""
	if !s.await(ctx, reply, func() bool {
		if s.buyFail.seq > mark {
			fail = s.buyFail.reason
			return true
		}
		return s.bought > mark
	}) {
		return errors.New("the vendor did not answer")
	}
	if fail != "" {
		return fmt.Errorf("cannot buy item %d: %s", item.GetEntry(), fail)
	}
	job.SetResult("items", strconv.FormatUint(uint64(count*max(1, item.GetStack())), 10))
	job.SetResult("copper", strconv.FormatUint(uint64(count)*uint64(item.GetPrice()), 10))
	job.SetDetail("bought %d x item %d", count*max(1, item.GetStack()), item.GetEntry())
	return nil
}

func (s *Service) repairJob(ctx context.Context, job *kit.Job, npc uint64) error {
	e, err := s.approach(ctx, job, npc, talkRange)
	if err != nil {
		return err
	}
	if !slices.Contains(e.GetRoles(), "repair") {
		return fmt.Errorf("%s does not repair", orName(e.GetName(), "the NPC"))
	}
	var me worldv1.Self
	if err := s.call(ctx, "world", "self", &emptypb.Empty{}, &me); err != nil {
		return err
	}
	w := wow.NewWriter(17)
	w.U64(npc)
	w.U64(0) // every item
	w.U8(0)  // not from the guild bank
	if err := s.send(ctx, wow.CMSG_REPAIR_ITEM, w.Bytes()); err != nil {
		return err
	}
	if delta, ok := s.moneySince(ctx, me.GetMoney()); ok {
		job.SetResult("copper", strconv.FormatInt(-delta, 10))
	}
	job.SetDetail("repaired all items")
	return nil
}

func (s *Service) useJob(ctx context.Context, job *kit.Job, guid uint64) error {
	e, err := s.approach(ctx, job, guid, lootRange)
	if err != nil {
		return err
	}
	if e.GetKind() != "gameobject" {
		return errors.New("use works on game objects; use talk for NPCs")
	}
	if err := s.send(ctx, wow.CMSG_GAMEOBJ_USE, u64(guid)); err != nil {
		return err
	}
	job.SetDetail("used %s", orName(e.GetName(), "the object"))
	return nil
}

// ---- helpers ----

// approach walks within range of an object and returns its latest state.
func (s *Service) approach(ctx context.Context, job *kit.Job, guid uint64, within float32) (*worldv1.Entity, error) {
	for attempt := 0; ; attempt++ {
		var e worldv1.Entity
		if err := s.call(ctx, "world", "object", &worldv1.ObjectRequest{Guid: guid}, &e); err != nil {
			if status.Code(err) == codes.NotFound {
				return nil, errors.New("target is not visible")
			}
			return nil, err
		}
		if e.GetDistance() <= within+1 {
			return &e, nil
		}
		if attempt == 3 {
			return nil, fmt.Errorf("could not reach %s (%.1f yards away)", orName(e.GetName(), "the target"), e.GetDistance())
		}
		job.SetDetail("walking to %s (%.0f yd)", orName(e.GetName(), "the target"), e.GetDistance())
		var mj kitv1.Job
		if err := s.call(ctx, "movement", "move_to", &movementv1.MoveRequest{X: e.GetX(), Y: e.GetY(), Z: e.GetZ(), Within: within}, &mj); err != nil {
			return nil, fmt.Errorf("cannot move: %w", err)
		}
		for mj.GetState() == kit.StateRunning { // short polls: each call is cut off after callTimeout
			if err := s.call(ctx, "movement", "wait", &kitv1.WaitRequest{Id: mj.GetId(), TimeoutMs: 2000}, &mj); err != nil {
				return nil, err
			}
		}
		if mj.GetState() != kit.StateSucceeded {
			return nil, fmt.Errorf("moving to %s: %s", orName(e.GetName(), "the target"), mj.GetError())
		}
	}
}

func (s *Service) inLog(ctx context.Context, quest uint32) bool {
	var me worldv1.Self
	if s.call(ctx, "world", "self", &emptypb.Empty{}, &me) != nil {
		return false
	}
	for _, q := range me.GetQuests() {
		if q.GetQuestId() == quest {
			return true
		}
	}
	return false
}

// moneySince waits briefly for the server's money update and returns the change.
func (s *Service) moneySince(ctx context.Context, before uint32) (int64, bool) {
	select {
	case <-ctx.Done():
		return 0, false
	case <-time.After(500 * time.Millisecond):
	}
	var me worldv1.Self
	if s.call(ctx, "world", "self", &emptypb.Empty{}, &me) != nil {
		return 0, false
	}
	return int64(me.GetMoney()) - int64(before), true
}

func (s *Service) bestChoice(ctx context.Context, choices []*interactv1.ItemCount) uint32 {
	var entries []uint32
	for _, c := range choices {
		entries = append(entries, c.GetEntry())
	}
	info := s.itemInfo(ctx, entries)
	best, value := uint32(0), uint32(0)
	for i, c := range choices {
		if v := info[c.GetEntry()].GetSellPrice() * max(1, c.GetCount()); v > value {
			best, value = uint32(i), v
		}
	}
	return best
}

func (s *Service) nameItems(ctx context.Context, d *interactv1.Dialog) {
	var lists [][]*interactv1.ItemCount
	if d.Progress != nil {
		lists = append(lists, d.Progress.Required)
	}
	if d.Reward != nil {
		lists = append(lists, d.Reward.Choices, d.Reward.Rewards)
	}
	var entries []uint32
	for _, l := range lists {
		for _, it := range l {
			entries = append(entries, it.Entry)
		}
	}
	for _, v := range d.Vendor {
		entries = append(entries, v.Entry)
	}
	info := s.itemInfo(ctx, entries)
	for _, l := range lists {
		for _, it := range l {
			it.Name = info[it.Entry].GetName()
		}
	}
	for _, v := range d.Vendor {
		v.Name = info[v.Entry].GetName()
	}
}

func (s *Service) itemInfo(ctx context.Context, entries []uint32) map[uint32]*worldv1.Item {
	slices.Sort(entries)
	entries = slices.Compact(entries)
	if len(entries) == 0 {
		return nil
	}
	var resp worldv1.ItemInfoResponse
	if s.call(ctx, "world", "item_info", &worldv1.ItemInfoRequest{Entries: entries[:min(len(entries), 100)]}, &resp) != nil {
		return nil
	}
	m := make(map[uint32]*worldv1.Item, len(resp.GetItems()))
	for _, it := range resp.GetItems() {
		m[it.GetEntry()] = it
	}
	return m
}

func (s *Service) start(kind string, guid uint64, fn func(context.Context, *kit.Job) error) (*kitv1.Job, error) {
	if guid == 0 {
		return nil, status.Error(codes.InvalidArgument, "a target GUID is required")
	}
	return s.jobs.Start(kind, fn).Proto(), nil
}

func (s *Service) mark() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

// await blocks until cond holds; cond runs with mu held and must not lock it.
func (s *Service) await(ctx context.Context, timeout time.Duration, cond func() bool) bool {
	t := time.NewTimer(timeout)
	defer t.Stop()
	for {
		s.mu.Lock()
		ok, ch := cond(), s.changed
		s.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-ch:
		case <-t.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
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

func guidQuest(npc uint64, quest uint32) []byte {
	w := wow.NewWriter(12)
	w.U64(npc)
	w.U32(quest)
	return w.Bytes()
}

func u64(v uint64) []byte {
	w := wow.NewWriter(8)
	w.U64(v)
	return w.Bytes()
}

func u32s(v uint32) string { return strconv.FormatUint(uint64(v), 10) }

func orName(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return name
}
