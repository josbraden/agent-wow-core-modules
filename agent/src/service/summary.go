package service

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	agentv1 "agentwow-core/agent/src/api/agentv1"
	interactv1 "agentwow-core/agent/src/api/interactv1"
	worldv1 "agentwow-core/agent/src/api/worldv1"
	"agentwow-core/agent/src/kit"
)

// Relevance tiers for nearby things, most urgent first.
const (
	tierThreat = iota
	tierLoot
	tierQuest
	tierHostile
	tierService
	tierPlayer
	tierObject
	tierOther // ambient: counted, never listed in the summary
)

var (
	questMarkers  = map[string]bool{"available": true, "available_rep": true, "reward": true, "reward2": true, "reward_rep": true}
	serviceRoles  = []string{"quest_giver", "vendor", "repair", "trainer", "flight_master", "innkeeper", "banker", "spirit_healer", "spirit_guide", "auctioneer", "stable_master"}
	usefulObjects = map[string]bool{"chest": true, "goober": true, "quest_giver": true}
)

type item struct {
	e      *worldv1.Entity
	marker string
	tier   int
}

func tierOf(e *worldv1.Entity, attacking bool, marker string) int {
	alive := !e.GetDead()
	switch {
	case alive && e.GetReaction() != "friendly" && (e.GetTargetingMe() || attacking):
		return tierThreat
	case e.GetLootable():
		return tierLoot
	case questMarkers[marker]:
		return tierQuest
	case alive && e.GetAttackable() && e.GetReaction() == "hostile":
		return tierHostile
	case len(services(e)) > 0:
		return tierService
	case e.GetKind() == "player":
		return tierPlayer
	case e.GetKind() == "gameobject" && usefulObjects[e.GetObjectType()]:
		return tierObject
	}
	return tierOther
}

func services(e *worldv1.Entity) []string {
	var out []string
	for _, r := range serviceRoles {
		if slices.Contains(e.GetRoles(), r) {
			out = append(out, words(r))
		}
	}
	return out
}

// prepare ranks nearby things, counts them, and names GUIDs in event text.
func (v *view) prepare() {
	attackers := map[uint64]bool{}
	for _, g := range v.combat.GetAttackers() {
		attackers[g] = true
	}
	markers := map[uint64]string{}
	for _, q := range v.givers.GetQuestGivers() {
		markers[q.GetGuid()] = q.GetStatus()
	}
	v.names, v.counts = map[string]string{}, &agentv1.NearbyCounts{}
	for _, e := range v.near.GetEntities() {
		if e.GetName() != "" {
			v.names[strconv.FormatUint(e.GetGuid(), 10)] = e.GetName()
		}
		v.counts.Total++
		if !e.GetDead() && e.GetAttackable() && e.GetReaction() == "hostile" {
			v.counts.Hostile++
		}
		if e.GetLootable() {
			v.counts.Lootable++
		}
		if slices.Contains(e.GetRoles(), "quest_giver") {
			v.counts.QuestGivers++
		}
		if e.GetKind() == "player" {
			v.counts.Players++
		}
		v.items = append(v.items, item{e: e, marker: markers[e.GetGuid()], tier: tierOf(e, attackers[e.GetGuid()], markers[e.GetGuid()])})
	}
	sort.SliceStable(v.items, func(i, j int) bool {
		if v.items[i].tier != v.items[j].tier {
			return v.items[i].tier < v.items[j].tier
		}
		return v.items[i].e.GetDistance() < v.items[j].e.GetDistance()
	})
	for _, e := range v.feed.events {
		if g := e.GetData()["guid"]; g != "" && v.names[g] != "" {
			e.Text = strings.ReplaceAll(e.Text, g, v.names[g])
		}
	}
}

func (v *view) fill(o *agentv1.Observation) {
	if v.selfOK {
		o.Self = &v.self
	}
	if v.mvOK {
		o.Movement = &v.mv
	}
	if v.combatOK {
		o.Combat = &v.combat
	}
	if v.dialogOpen() {
		o.Dialog = &v.dialog
	}
	if v.nearOK {
		o.Counts = v.counts
	}
	for _, it := range v.items[:min(len(v.items), v.limit)] {
		o.Nearby = append(o.Nearby, it.e)
	}
	o.Quests, o.Jobs, o.Events = v.quests(), v.jobs, v.feed.events
}

// quests prefers interact's log, which carries titles; world's has IDs only.
func (v *view) quests() []*interactv1.QuestLogEntry {
	if v.qlogOK {
		return v.qlog.GetQuests()
	}
	var out []*interactv1.QuestLogEntry
	for _, q := range v.self.GetQuests() {
		out = append(out, &interactv1.QuestLogEntry{QuestId: q.GetQuestId(), Complete: q.GetComplete(), Failed: q.GetFailed(), Counts: q.GetCounts()})
	}
	return out
}

// dialogOpen reports an NPC window that is still plausibly open: the server
// never says when one closes, so require the NPC to be within 10 yards.
func (v *view) dialogOpen() bool {
	if !v.dialogOK || v.dialog.GetKind() == "" || v.dialog.GetKind() == "none" {
		return false
	}
	for _, e := range v.near.GetEntities() {
		if e.GetGuid() == v.dialog.GetNpc() {
			return e.GetDistance() <= 10
		}
	}
	return false
}

func (v *view) summary() string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if v.selfOK {
		s := &v.self
		power := ""
		if s.GetMaxPower() > 0 {
			power = fmt.Sprintf(", %s %d/%d", words(s.GetPowerType()), s.GetPower(), s.GetMaxPower())
		}
		line("%s, level %d %s %s. HP %d/%d%s. XP %d/%d. Money %s.", orName(s.GetName(), "You"), s.GetLevel(), words(s.GetRace()),
			words(s.GetClass()), s.GetHealth(), s.GetMaxHealth(), power, s.GetXp(), s.GetNextLevelXp(), money(s.GetMoney()))
		switch {
		case s.GetGhost():
			line("You are a ghost: run back and resurrect with combat.revive.")
		case s.GetDead():
			line("You are dead: release your spirit and run back with combat.revive.")
		}
		if s.GetTalentPoints() > 0 {
			line("%d unspent talent points.", s.GetTalentPoints())
		}
	}
	if v.mvOK {
		phase := v.mv.GetPhase()
		if v.mv.GetMoving() {
			phase = fmt.Sprintf("moving, %.0f yd to go", v.mv.GetRemaining())
		}
		line("Map %d at (%.1f, %.1f, %.1f), %s.", v.mv.GetMap(), v.mv.GetX(), v.mv.GetY(), v.mv.GetZ(), phase)
	}
	if v.combat.GetAutoAttacking() {
		line("Auto-attacking %s.", v.name(v.combat.GetAttackTarget()))
	}
	if sp := v.combat.GetCastingSpell(); sp != 0 {
		line("Casting spell %d, %d ms left.", sp, v.combat.GetCastRemainingMs())
	}
	var threats, others []string
	for _, it := range v.items {
		switch {
		case it.tier == tierThreat:
			threats = append(threats, label(it))
		case it.tier < tierOther && len(others) < v.limit:
			others = append(others, label(it))
		}
	}
	if len(threats) > 0 {
		line("Threats: %s.", strings.Join(threats, "; "))
	}
	for _, j := range v.jobs {
		line("%s", jobLine(j, v.now))
	}
	if v.dialogOpen() {
		line("%s", v.dialogLine())
	}
	if v.nearOK {
		rest := int(v.counts.GetTotal()) - len(threats) - len(others)
		switch {
		case len(threats)+len(others) == 0:
			line("Nothing notable within %.0f yd.", v.radius)
		case len(others) > 0 && rest > 0:
			line("Nearby within %.0f yd: %s; +%d more.", v.radius, strings.Join(others, "; "), rest)
		case len(others) > 0:
			line("Nearby within %.0f yd: %s.", v.radius, strings.Join(others, "; "))
		}
	}
	if qs := v.quests(); len(qs) > 0 {
		parts := make([]string, 0, len(qs))
		for _, q := range qs {
			parts = append(parts, questLine(q))
		}
		line("Quests: %s.", strings.Join(parts, "; "))
	}
	if evs := v.feed.events; len(evs) > 0 {
		var parts []string
		for _, e := range evs[max(0, len(evs)-8):] {
			parts = append(parts, strings.TrimSuffix(e.GetText(), "."))
		}
		more := ""
		if len(evs) > 8 || v.feed.more {
			more = " (more in events)"
		}
		line("Since last look: %s%s.", strings.Join(parts, "; "), more)
	}
	if len(v.errors) > 0 {
		line("Unavailable: %s.", strings.Join(v.errors, "; "))
	}
	return strings.TrimSpace(b.String())
}

func label(it item) string {
	e := it.e
	var tags []string
	switch it.tier {
	case tierThreat:
		tags = append(tags, fmt.Sprintf("L%d %s", e.GetLevel(), e.GetReaction()), fmt.Sprintf("%d/%d hp", e.GetHealth(), e.GetMaxHealth()))
		if e.GetTargetingMe() {
			tags = append(tags, "targeting you")
		}
	case tierLoot:
		tags = append(tags, "lootable")
	case tierQuest:
		tags = append(tags, "quest "+it.marker)
	case tierHostile:
		tags = append(tags, fmt.Sprintf("L%d hostile", e.GetLevel()))
	case tierService:
		tags = append(tags, strings.Join(services(e), ", "))
		if it.marker != "" {
			tags = append(tags, "quest "+words(it.marker))
		}
	case tierPlayer:
		tags = append(tags, strings.TrimSpace(fmt.Sprintf("player L%d %s %s", e.GetLevel(), words(e.GetRace()), words(e.GetClass()))))
	case tierObject:
		tags = append(tags, words(e.GetObjectType()))
	}
	tags = append(tags, fmt.Sprintf("%.0f yd", e.GetDistance()))
	return fmt.Sprintf("%s (%s)", orName(e.GetName(), "unnamed "+e.GetKind()), strings.Join(tags, ", "))
}

func jobLine(j *agentv1.ModuleJob, now time.Time) string {
	job := j.GetJob()
	name := j.GetModule() + "." + job.GetKind()
	if job.GetState() == kit.StateRunning {
		return fmt.Sprintf("%s running: %s.", name, strings.TrimSuffix(job.GetDetail(), "."))
	}
	what := job.GetDetail()
	if job.GetError() != "" {
		what = job.GetError()
	}
	ago := now.Sub(time.UnixMilli(int64(job.GetEndedUnixMs()))).Round(time.Second)
	return fmt.Sprintf("%s %s %s ago: %s.", name, job.GetState(), ago, strings.TrimSuffix(what, "."))
}

func (v *view) dialogLine() string {
	d := &v.dialog
	var what string
	switch d.GetKind() {
	case "gossip":
		what = fmt.Sprintf("gossip menu with %d options and %d quests", len(d.GetOptions()), len(d.GetQuests()))
	case "quest_list":
		what = fmt.Sprintf("quest list with %d quests", len(d.GetQuests()))
	case "quest_details":
		what = fmt.Sprintf("quest offer %q", d.GetDetails().GetTitle())
	case "quest_progress":
		what = fmt.Sprintf("hand-in screen for %q", d.GetProgress().GetTitle())
	case "quest_reward":
		what = fmt.Sprintf("reward choice for %q (%d choices)", d.GetReward().GetTitle(), len(d.GetReward().GetChoices()))
	case "vendor":
		what = fmt.Sprintf("vendor list with %d items", len(d.GetVendor()))
	default:
		what = d.GetKind()
	}
	return fmt.Sprintf("Open window: %s from %s; read it with interact.dialog.", what, v.name(d.GetNpc()))
}

func questLine(q *interactv1.QuestLogEntry) string {
	title := q.GetTitle()
	if title == "" {
		title = "quest " + strconv.FormatUint(uint64(q.GetQuestId()), 10)
	}
	switch {
	case q.GetFailed():
		return title + " (failed)"
	case q.GetComplete():
		return title + " (complete, turn in)"
	}
	var counts []string
	for _, c := range q.GetCounts() {
		if c > 0 {
			counts = append(counts, strconv.FormatUint(uint64(c), 10))
		}
	}
	if len(counts) > 0 {
		return fmt.Sprintf("%s (progress %s)", title, strings.Join(counts, ", "))
	}
	return title
}

func (v *view) name(g uint64) string {
	if n := v.names[strconv.FormatUint(g, 10)]; n != "" {
		return n
	}
	return "unit " + strconv.FormatUint(g, 10)
}

func money(c uint32) string {
	g, s := c/10000, c/100%100
	switch {
	case g > 0:
		return fmt.Sprintf("%dg %ds %dc", g, s, c%100)
	case s > 0:
		return fmt.Sprintf("%ds %dc", s, c%100)
	}
	return fmt.Sprintf("%dc", c)
}

func words(s string) string { return strings.ReplaceAll(s, "_", " ") }

func orName(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return name
}
