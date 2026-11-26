package service

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	agentv1 "agentwow-core/agent/src/api/agentv1"
	combatv1 "agentwow-core/agent/src/api/combatv1"
	interactv1 "agentwow-core/agent/src/api/interactv1"
	kitv1 "agentwow-core/agent/src/api/kitv1"
	movementv1 "agentwow-core/agent/src/api/movementv1"
	worldv1 "agentwow-core/agent/src/api/worldv1"
	"agentwow-core/agent/src/kit"
	"agentwow-core/agent/src/kittest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const (
	vermin = uint64(0xF130000006000101)
	worker = uint64(0xF130000007000102)
	wolf   = uint64(0xF13000012A000103)
	dughan = uint64(0xF130000107000104)
	rabbit = uint64(0xF130000079000105)
	bob    = uint64(77)
)

// stub answers for the four dependency modules, with real kit event logs.
type stub struct {
	fake *kit.FakeSession
	logs map[string]*kit.Log
}

func newStub() *stub {
	st := &stub{fake: kit.NewFakeSession(), logs: map[string]*kit.Log{}}
	for _, m := range eventModules {
		l := kit.NewLog(64)
		st.logs[m] = l
		st.fake.Handle(m, "events", func(_ context.Context, a *anypb.Any) (proto.Message, error) {
			var r kitv1.EventsRequest
			if err := a.UnmarshalTo(&r); err != nil {
				return nil, err
			}
			return l.EventsRPC(&r), nil
		})
	}
	return st
}

func (st *stub) reply(module, method string, m proto.Message) {
	st.fake.Handle(module, method, func(context.Context, *anypb.Any) (proto.Message, error) { return m, nil })
}

func (st *stub) fail(module, method string, code codes.Code) {
	st.fake.Handle(module, method, func(context.Context, *anypb.Any) (proto.Message, error) { return nil, status.Error(code, "down") })
}

func scene() *stub {
	st := newStub()
	st.reply("world", "self", &worldv1.Self{Guid: 42, Name: "Arlen", Level: 5, Race: "human", Class: "warrior", Health: 87, MaxHealth: 120,
		PowerType: "rage", Power: 25, MaxPower: 100, Xp: 300, NextLevelXp: 640, Money: 12345})
	st.reply("world", "nearby", &worldv1.NearbyResponse{Entities: []*worldv1.Entity{
		{Guid: vermin, Kind: "creature", Name: "Kobold Vermin", Level: 2, Dead: true, Lootable: true, Reaction: "hostile", Distance: 6},
		{Guid: worker, Kind: "creature", Name: "Kobold Worker", Level: 3, Health: 40, MaxHealth: 40, Reaction: "hostile", Attackable: true, TargetingMe: true, Distance: 14},
		{Guid: rabbit, Kind: "creature", Name: "Rabbit", Level: 1, Health: 5, MaxHealth: 5, Reaction: "neutral", Attackable: true, Distance: 18},
		{Guid: bob, Kind: "player", Name: "Bob", Level: 12, Race: "night_elf", Class: "druid", Reaction: "friendly", Distance: 25},
		{Guid: wolf, Kind: "creature", Name: "Young Wolf", Level: 2, Health: 30, MaxHealth: 30, Reaction: "hostile", Attackable: true, Distance: 30},
		{Guid: dughan, Kind: "creature", Name: "Marshal Dughan", Level: 60, Reaction: "friendly", Roles: []string{"gossip", "quest_giver"}, Distance: 38},
	}})
	st.reply("movement", "state", &movementv1.MovementState{Ready: true, Phase: "idle", X: -8913.2, Y: -136.7, Z: 81.9})
	st.reply("combat", "status", &combatv1.CombatStatus{AutoAttacking: true, AttackTarget: worker, Attackers: []uint64{worker}})
	st.reply("combat", "job", &kitv1.Job{Id: "combat-3", Kind: "engage", State: kit.StateRunning, Detail: "fighting Kobold Worker (40/40 hp, 14.0 yd)"})
	st.reply("interact", "job", &kitv1.Job{Id: "interact-1", Kind: "loot", State: kit.StateSucceeded,
		Detail: "looted 37 copper and 1 item stacks from Kobold Vermin", EndedUnixMs: uint64(time.Now().Add(-5 * time.Second).UnixMilli())})
	st.fail("movement", "job", codes.NotFound)
	st.reply("interact", "dialog", &interactv1.Dialog{Kind: "none"})
	st.reply("interact", "quest_log", &interactv1.QuestLogResponse{Quests: []*interactv1.QuestLogEntry{
		{QuestId: 33, Title: "Wolves Across the Border", Counts: []uint32{3, 0, 0, 0}}, {QuestId: 34, Title: "Kobold Camp Cleanup", Complete: true}}})
	st.reply("interact", "quest_givers", &interactv1.QuestGiversResponse{QuestGivers: []*interactv1.QuestGiver{{Guid: dughan, Status: "reward", Name: "Marshal Dughan"}}})
	return st
}

func TestManifest(t *testing.T) {
	kittest.CheckManifest(t, kittest.Module{Dir: "../..", Name: "agent", Requires: []string{"movement", "world", "combat", "interact"},
		File: agentv1.File_agent_proto, RPC: map[string]string{"observe": agentv1.Agent_Observe_FullMethodName, "events": agentv1.Agent_Events_FullMethodName}})
}

func TestObserveBriefsTheSituation(t *testing.T) {
	st := scene()
	st.logs["combat"].Add("kill", fmt.Sprintf("killed %d for 45 xp", vermin), "guid", strconv.FormatUint(vermin, 10), "xp", "45")
	st.logs["world"].Add("bad_packet", "SMSG_TEST: truncated")
	s := New(st.fake)
	obs, err := s.Observe(t.Context(), &agentv1.ObserveRequest{Limit: 4})
	if err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("AGENT_SUMMARY_OUT"); out != "" { // used to refresh the README example
		os.WriteFile(out, []byte(obs.Summary), 0o644)
	}
	for _, want := range []string{
		"Arlen, level 5 human warrior. HP 87/120, rage 25/100. XP 300/640. Money 1g 23s 45c.",
		"Map 0 at (-8913.2, -136.7, 81.9), idle.",
		"Auto-attacking Kobold Worker.",
		"Threats: Kobold Worker (L3 hostile, 40/40 hp, targeting you, 14 yd).",
		"combat.engage running: fighting Kobold Worker (40/40 hp, 14.0 yd).",
		"interact.loot succeeded 5s ago: looted 37 copper",
		"Nearby within 40 yd: Kobold Vermin (lootable, 6 yd); Marshal Dughan (quest reward, 38 yd); Young Wolf (L2 hostile, 30 yd); Bob (player L12 night elf druid, 25 yd); +1 more.",
		"Quests: Wolves Across the Border (progress 3); Kobold Camp Cleanup (complete, turn in).",
		"Since last look: killed Kobold Vermin for 45 xp.",
	} {
		if !strings.Contains(obs.Summary, want) {
			t.Errorf("summary is missing %q", want)
		}
	}
	if t.Failed() || strings.Contains(obs.Summary, "SMSG_TEST") || len(obs.Errors) != 0 {
		t.Fatalf("summary:\n%s\nerrors: %v", obs.Summary, obs.Errors)
	}
	var order []uint64
	for _, e := range obs.Nearby {
		order = append(order, e.Guid)
	}
	if !slices.Equal(order, []uint64{worker, vermin, dughan, wolf}) {
		t.Fatalf("nearby order %v", order)
	}
	if c := obs.Counts; c.Total != 6 || c.Hostile != 2 || c.Lootable != 1 || c.QuestGivers != 1 || c.Players != 1 {
		t.Fatalf("counts %v", c)
	}
	if len(obs.Jobs) != 2 || obs.Self.GetName() != "Arlen" || obs.Dialog != nil || len(obs.Events) != 1 || len(obs.Quests) != 2 {
		t.Fatalf("structured observation %v", obs)
	}
	if !strings.Contains(obs.Cursor, "combat=1") || !strings.Contains(obs.Cursor, "world=1") {
		t.Fatalf("cursor %q", obs.Cursor)
	}
	again, _ := s.Observe(t.Context(), &agentv1.ObserveRequest{Cursor: obs.Cursor})
	if len(again.Events) != 0 || strings.Contains(again.Summary, "Since last look") {
		t.Fatalf("events must be delivered once: %v", again.Events)
	}
	st.logs["interact"].Add("quest_progress", "quest 33: 4/8 (creature or object 299)")
	third, _ := s.Observe(t.Context(), &agentv1.ObserveRequest{Cursor: again.Cursor, Format: "text"})
	if !strings.Contains(third.Summary, "Since last look: quest 33: 4/8") || third.Self != nil || len(third.Nearby) != 0 {
		t.Fatalf("text observation %v", third)
	}
}

func TestObserveDegradesGracefully(t *testing.T) {
	st := scene()
	st.fail("interact", "dialog", codes.Unavailable)
	st.fail("world", "nearby", codes.DeadlineExceeded)
	s := New(st.fake)
	obs, err := s.Observe(t.Context(), &agentv1.ObserveRequest{SkipMarkers: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(obs.Errors) != 2 || !strings.HasPrefix(obs.Errors[0], "interact.dialog") || !strings.HasPrefix(obs.Errors[1], "world.nearby") {
		t.Fatalf("errors %v", obs.Errors)
	}
	if !strings.Contains(obs.Summary, "Arlen, level 5") || !strings.Contains(obs.Summary, "Unavailable: interact.dialog") || obs.Counts != nil || len(obs.Nearby) != 0 {
		t.Fatalf("degraded observation:\n%s", obs.Summary)
	}
	if _, err := s.Observe(t.Context(), &agentv1.ObserveRequest{Format: "xml"}); status.Code(err) != codes.InvalidArgument {
		t.Fatal("unknown formats must be rejected")
	}
	if j, _ := s.Observe(t.Context(), &agentv1.ObserveRequest{Format: "json"}); j.Summary != "" || j.Self.GetName() != "Arlen" {
		t.Fatalf("json observation %v", j)
	}
}

func TestEventsMergeModulesInTimeOrder(t *testing.T) {
	st := newStub()
	for _, m := range []string{"movement", "combat", "world"} {
		st.logs[m].Add(m+"_event", m+" happened")
		time.Sleep(3 * time.Millisecond)
	}
	st.logs["world"].Add("bad_packet", "noise")
	s := New(st.fake)
	r, err := s.Events(t.Context(), &agentv1.EventsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range r.Events {
		got = append(got, e.Module)
	}
	if !slices.Equal(got, []string{"movement", "combat", "world"}) {
		t.Fatalf("merged order %v", got)
	}
	if r2, _ := s.Events(t.Context(), &agentv1.EventsRequest{Cursor: r.Cursor}); len(r2.Events) != 0 {
		t.Fatalf("nothing new expected: %v", r2.Events)
	}
	if r3, _ := s.Events(t.Context(), &agentv1.EventsRequest{Verbose: true}); len(r3.Events) != 4 {
		t.Fatalf("verbose feed %v", r3.Events)
	}
	if c := parseCursor("world=3; combat=2;bogus=1;junk"); len(c) != 2 || c.String() != "combat=2;world=3" {
		t.Fatalf("cursor %v", c)
	}
	for i := range 5 {
		st.logs["combat"].Add("tick", "tick "+strconv.Itoa(i))
	}
	r4, _ := s.Events(t.Context(), &agentv1.EventsRequest{Cursor: r.Cursor, Limit: 2})
	r5, _ := s.Events(t.Context(), &agentv1.EventsRequest{Cursor: r4.Cursor, Limit: 10})
	if len(r4.Events) != 2 || !r4.More || len(r5.Events) != 3 || r5.Events[0].Text != "tick 2" {
		t.Fatalf("paging: %v then %v", r4.Events, r5.Events)
	}
	for _, m := range eventModules {
		st.fail(m, "events", codes.Internal)
	}
	if _, err := s.Events(t.Context(), &agentv1.EventsRequest{}); status.Code(err) != codes.Aborted {
		t.Fatalf("all modules down: %v", err)
	}
}
