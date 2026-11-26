// Package service implements the agent module: a one-call situation briefing
// for LLM agents and a merged event feed. It only reads from other modules; it
// subscribes to no packets and sends none.
package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	agentv1 "agentwow-core/agent/src/api/agentv1"
	combatv1 "agentwow-core/agent/src/api/combatv1"
	interactv1 "agentwow-core/agent/src/api/interactv1"
	kitv1 "agentwow-core/agent/src/api/kitv1"
	movementv1 "agentwow-core/agent/src/api/movementv1"
	worldv1 "agentwow-core/agent/src/api/worldv1"
	"agentwow-core/agent/src/kit"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	callTimeout = 3 * time.Second
	freshEvents = 10 // events returned when starting without a cursor
	recentJob   = time.Minute
	pageSize    = 200 // kit.Log's largest page
)

var (
	eventModules = []string{"movement", "world", "combat", "interact"}
	jobModules   = []string{"movement", "combat", "interact"}
	noise        = map[string]bool{"bad_packet": true}
)

// Service is the agent module.
type Service struct {
	agentv1.UnimplementedAgentServer
	session modv1.SessionClient
}

// New returns the agent module.
func New(session modv1.SessionClient) *Service { return &Service{session: session} }

// view holds one observation's inputs while it is assembled.
type view struct {
	radius   float32
	limit    int
	now      time.Time
	self     worldv1.Self
	near     worldv1.NearbyResponse
	mv       movementv1.MovementState
	combat   combatv1.CombatStatus
	dialog   interactv1.Dialog
	qlog     interactv1.QuestLogResponse
	givers   interactv1.QuestGiversResponse
	jobs     []*agentv1.ModuleJob
	feed     feed
	errors   []string
	items    []item
	counts   *agentv1.NearbyCounts
	names    map[string]string
	selfOK   bool
	nearOK   bool
	mvOK     bool
	combatOK bool
	dialogOK bool
	qlogOK   bool
	giversOK bool
}

func (s *Service) Observe(ctx context.Context, req *agentv1.ObserveRequest) (*agentv1.Observation, error) {
	radius := req.GetRadius()
	if !(radius > 0) {
		radius = 40
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 8
	}
	format := strings.ToLower(req.GetFormat())
	switch format {
	case "":
		format = "both"
	case "both", "text", "json":
	default:
		return nil, status.Error(codes.InvalidArgument, "format must be both, text, or json")
	}
	v := &view{radius: min(radius, 100), limit: min(limit, 50), now: time.Now()}
	f := &fanout{ctx: ctx, s: s, ok: map[proto.Message]bool{}}
	f.call("world", "self", &emptypb.Empty{}, &v.self)
	f.call("world", "nearby", &worldv1.NearbyRequest{Radius: v.radius, Limit: 200}, &v.near)
	f.call("movement", "state", &emptypb.Empty{}, &v.mv)
	f.call("combat", "status", &emptypb.Empty{}, &v.combat)
	f.call("interact", "dialog", &emptypb.Empty{}, &v.dialog)
	f.call("interact", "quest_log", &emptypb.Empty{}, &v.qlog)
	if !req.GetSkipMarkers() {
		f.call("interact", "quest_givers", &emptypb.Empty{}, &v.givers)
	}
	jobs := make([]*agentv1.ModuleJob, 0, len(jobModules))
	for _, m := range jobModules {
		j := &agentv1.ModuleJob{Module: m, Job: &kitv1.Job{}}
		jobs = append(jobs, j)
		f.optional(m, "job", &kitv1.JobRequest{}, j.Job)
	}
	cur := parseCursor(req.GetCursor())
	f.do(func() { v.feed = s.events(ctx, cur, 50, false) })
	f.wait()
	v.selfOK, v.nearOK, v.mvOK, v.combatOK = f.ok[&v.self], f.ok[&v.near], f.ok[&v.mv], f.ok[&v.combat]
	v.dialogOK, v.qlogOK, v.giversOK = f.ok[&v.dialog], f.ok[&v.qlog], f.ok[&v.givers]
	for _, j := range jobs {
		if f.ok[j.Job] && (j.Job.GetState() == kit.StateRunning || v.now.Sub(time.UnixMilli(int64(j.Job.GetEndedUnixMs()))) < recentJob) {
			v.jobs = append(v.jobs, j)
		}
	}
	v.errors = append(f.errs, v.feed.errs...)
	sort.Strings(v.errors)
	v.prepare()
	obs := &agentv1.Observation{Cursor: v.feed.cursor.String(), More: v.feed.more, Errors: v.errors, TimeUnixMs: uint64(v.now.UnixMilli())}
	if format != "json" {
		obs.Summary = v.summary()
	}
	if format != "text" {
		v.fill(obs)
	}
	return obs, nil
}

func (s *Service) Events(ctx context.Context, req *agentv1.EventsRequest) (*agentv1.EventsResponse, error) {
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 100
	}
	res := s.events(ctx, parseCursor(req.GetCursor()), min(limit, 500), req.GetVerbose())
	if len(res.errs) == len(eventModules) {
		return nil, status.Error(codes.Aborted, "no module answered: "+strings.Join(res.errs, "; "))
	}
	return &agentv1.EventsResponse{Events: res.events, Cursor: res.cursor.String(), More: res.more, Dropped: res.dropped}, nil
}

// ---- event feed ----

// cursor records, per module, the last event sequence number delivered.
type cursor map[string]uint64

func parseCursor(s string) cursor {
	c := cursor{}
	for _, part := range strings.Split(s, ";") {
		k, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		if n, err := strconv.ParseUint(val, 10, 64); ok && err == nil && slices.Contains(eventModules, k) {
			c[k] = n
		}
	}
	return c
}

func (c cursor) String() string {
	parts := make([]string, 0, len(c))
	for _, k := range slices.Sorted(maps.Keys(c)) {
		parts = append(parts, k+"="+strconv.FormatUint(c[k], 10))
	}
	return strings.Join(parts, ";")
}

type feed struct {
	events  []*agentv1.Event
	cursor  cursor
	more    bool
	dropped uint64
	errs    []string
}

// events reads every module's log after the cursor and merges the results by
// time. Without a cursor it starts at the end and keeps the newest few.
func (s *Service) events(ctx context.Context, cur cursor, limit int, verbose bool) feed {
	fresh := len(cur) == 0
	res := feed{cursor: cursor{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range eventModules {
		wg.Add(1)
		go func() {
			defer wg.Done()
			evs, next, more, dropped, err := s.moduleEvents(ctx, m, cur[m], fresh, limit, verbose)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.errs = append(res.errs, fmt.Sprintf("%s.events: %s", m, status.Convert(err).Message()))
				if v, ok := cur[m]; ok {
					res.cursor[m] = v
				}
				return
			}
			res.events = append(res.events, evs...)
			res.cursor[m], res.more, res.dropped = next, res.more || more, res.dropped+dropped
		}()
	}
	wg.Wait()
	sort.SliceStable(res.events, func(i, j int) bool { return res.events[i].TimeUnixMs < res.events[j].TimeUnixMs })
	if fresh && len(res.events) > freshEvents {
		res.events = res.events[len(res.events)-freshEvents:]
	}
	sort.Strings(res.errs)
	return res
}

func (s *Service) moduleEvents(ctx context.Context, module string, since uint64, fresh bool, limit int, verbose bool) (out []*agentv1.Event, next uint64, more bool, dropped uint64, err error) {
	next = since
	for range 5 {
		var r kitv1.EventsResponse
		if err := s.call(ctx, module, "events", &kitv1.EventsRequest{Since: next, Limit: pageSize}, &r); err != nil {
			return nil, since, false, 0, err
		}
		dropped += r.GetDropped()
		if len(r.GetEvents()) == 0 {
			return out, r.GetNext(), false, dropped, nil // also resets the cursor after a module restart
		}
		for _, e := range r.GetEvents() {
			if !fresh && len(out) >= limit {
				return out, next, true, dropped, nil
			}
			if verbose || !noise[e.GetType()] {
				out = append(out, &agentv1.Event{Module: module, TimeUnixMs: e.GetTimeUnixMs(), Type: e.GetType(), Text: e.GetText(), Data: e.GetData()})
			}
			next = e.GetSeq()
		}
		if len(r.GetEvents()) < pageSize {
			break
		}
	}
	if fresh && len(out) > freshEvents {
		out = out[len(out)-freshEvents:]
	}
	return out, next, more, dropped, nil
}

// ---- fan-out ----

// fanout runs dependency calls concurrently. A failed call leaves its section
// out of the observation instead of failing the whole call.
type fanout struct {
	ctx  context.Context
	s    *Service
	wg   sync.WaitGroup
	mu   sync.Mutex
	errs []string
	ok   map[proto.Message]bool
}

func (f *fanout) call(module, method string, in, out proto.Message) {
	f.run(module, method, in, out, false)
}

// optional treats NotFound (for example, a module with no jobs yet) as absent, not as an error.
func (f *fanout) optional(module, method string, in, out proto.Message) {
	f.run(module, method, in, out, true)
}

func (f *fanout) run(module, method string, in, out proto.Message, optional bool) {
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		err := f.s.call(f.ctx, module, method, in, out)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case err == nil:
			f.ok[out] = true
		case optional && status.Code(err) == codes.NotFound:
		default:
			f.errs = append(f.errs, fmt.Sprintf("%s.%s: %s", module, method, status.Convert(err).Message()))
		}
	}()
}

func (f *fanout) do(fn func()) {
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		fn()
	}()
}

func (f *fanout) wait() { f.wg.Wait() }

func (s *Service) call(ctx context.Context, module, method string, req, resp proto.Message) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return kit.Call(ctx, s.session, module, method, req, resp)
}
