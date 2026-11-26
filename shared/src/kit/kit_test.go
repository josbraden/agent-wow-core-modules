package kit

import (
	"context"
	"errors"
	"testing"
	"time"

	kitv1 "agentwow-core/shared/src/api/kitv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestJobs(t *testing.T) {
	jobs := NewJobs(t.Context(), "t")
	release := make(chan struct{})
	first := jobs.Start("wait", func(ctx context.Context, j *Job) error {
		j.SetDetail("waiting")
		select {
		case <-release:
			j.SetResult("ok", "yes")
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	})
	if got, _ := jobs.WaitRPC(t.Context(), &kitv1.WaitRequest{TimeoutMs: 20}); got.State != StateRunning || got.Detail != "waiting" {
		t.Fatalf("running job: %v", got)
	}
	close(release)
	first.Wait(t.Context(), time.Second)
	if p := first.Proto(); p.State != StateSucceeded || p.Result["ok"] != "yes" || p.EndedUnixMs == 0 {
		t.Fatalf("succeeded job: %v", p)
	}
	failing := jobs.Start("fail", func(context.Context, *Job) error { return errors.New("boom") })
	failing.Wait(t.Context(), time.Second)
	if p := failing.Proto(); p.State != StateFailed || p.Error != "boom" {
		t.Fatalf("failed job: %v", p)
	}
	block := func(ctx context.Context, _ *Job) error { <-ctx.Done(); return context.Cause(ctx) }
	old := jobs.Start("a", block)
	jobs.Start("b", block)
	old.Wait(t.Context(), time.Second)
	if p := old.Proto(); p.State != StateCanceled || p.Error != "superseded by b" {
		t.Fatalf("superseded job: %v", p)
	}
	if p, err := jobs.CancelRPC(t.Context(), &kitv1.JobRequest{}); err != nil || p.State != StateCanceled {
		t.Fatalf("cancel: %v %v", p, err)
	}
	if _, err := jobs.GetRPC(&kitv1.JobRequest{Id: "nope"}); status.Code(err) != codes.NotFound {
		t.Fatal("unknown job must be NotFound")
	}
	jobs.Drain("done", time.Second)
}

func TestLog(t *testing.T) {
	l := NewLog(3)
	for i := range 5 {
		l.Add("e", "event", "i", string(rune('0'+i)))
	}
	r := l.Since(0, 0)
	if len(r.Events) != 3 || r.Events[0].Seq != 3 || r.Next != 5 || r.Dropped != 2 {
		t.Fatalf("since 0: %v", r)
	}
	if r = l.Since(4, 10); len(r.Events) != 1 || r.Events[0].Data["i"] != "4" || r.Next != 5 {
		t.Fatalf("since 4: %v", r)
	}
	if r = l.Since(5, 10); len(r.Events) != 0 || r.Next != 5 {
		t.Fatalf("caught up: %v", r)
	}
}

func TestSafe(t *testing.T) {
	if status.Code(Safe(status.Error(codes.Unavailable, "x"))) != codes.Aborted {
		t.Fatal("Unavailable must never escape a module")
	}
	if status.Code(Safe(errors.New("plain"))) != codes.Internal || Safe(nil) != nil {
		t.Fatal("plain errors need a code")
	}
	if status.Code(Safe(context.Canceled)) != codes.Canceled {
		t.Fatal("context errors keep their meaning")
	}
}
