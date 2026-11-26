// Code synced from shared/src/kit by scripts/sync.sh. DO NOT EDIT.

package kit

import (
	"sync"
	"time"

	kitv1 "agentwow-core/interact/src/api/kitv1"
)

// Log is a bounded, sequenced event log that agents read incrementally.
type Log struct {
	mu    sync.Mutex
	buf   []*kitv1.Event
	limit int
	seq   uint64
}

// NewLog keeps the latest limit events.
func NewLog(limit int) *Log { return &Log{limit: limit} }

// Add appends an event; kv holds alternating keys and values.
func (l *Log) Add(typ, text string, kv ...string) {
	e := &kitv1.Event{Type: typ, Text: text, TimeUnixMs: uint64(time.Now().UnixMilli())}
	if len(kv) > 1 {
		e.Data = make(map[string]string, len(kv)/2)
		for i := 0; i+1 < len(kv); i += 2 {
			e.Data[kv[i]] = kv[i+1]
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	e.Seq = l.seq
	l.buf = append(l.buf, e)
	if len(l.buf) >= 2*l.limit {
		l.buf = append([]*kitv1.Event(nil), l.buf[len(l.buf)-l.limit:]...)
	}
}

// Since returns up to limit events with seq greater than since.
func (l *Log) Since(since uint64, limit int) *kitv1.EventsResponse {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	window := l.buf[max(0, len(l.buf)-l.limit):]
	resp := &kitv1.EventsResponse{Next: min(since, l.seq)}
	if len(window) > 0 && since+1 < window[0].Seq {
		resp.Dropped = window[0].Seq - since - 1
	}
	for _, e := range window {
		if e.Seq > since {
			resp.Events = append(resp.Events, e)
			resp.Next = e.Seq
			if len(resp.Events) == limit {
				break
			}
		}
	}
	return resp
}

// EventsRPC implements the standard events method.
func (l *Log) EventsRPC(req *kitv1.EventsRequest) *kitv1.EventsResponse {
	return l.Since(req.GetSince(), int(req.GetLimit()))
}
