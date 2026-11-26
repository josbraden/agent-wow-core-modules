// Code synced from shared/src/kit by scripts/sync.sh. DO NOT EDIT.

package kit

import (
	"bytes"
	"context"
	"sync"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

// SentPacket is one packet sent through a FakeSession.
type SentPacket struct {
	Opcode  uint32
	Payload []byte
}

// FakeSession is an in-memory modv1.SessionClient for module tests.
type FakeSession struct {
	modv1.SessionClient
	start    time.Time
	mu       sync.Mutex
	sent     []SentPacket
	handlers map[string]func(context.Context, *anypb.Any) (proto.Message, error)
	sendErr  error
}

// NewFakeSession returns a fake whose clock starts at 10 000 ms.
func NewFakeSession() *FakeSession {
	return &FakeSession{start: time.Now(), handlers: map[string]func(context.Context, *anypb.Any) (proto.Message, error){}}
}

func (f *FakeSession) SendPacket(ctx context.Context, req *modv1.SendPacketRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.sent = append(f.sent, SentPacket{Opcode: req.GetOpcode(), Payload: bytes.Clone(req.GetPayload())})
	return &emptypb.Empty{}, nil
}

func (f *FakeSession) GetClock(context.Context, *emptypb.Empty, ...grpc.CallOption) (*modv1.ClockResponse, error) {
	return &modv1.ClockResponse{ClientTimeMs: 10000 + uint32(time.Since(f.start).Milliseconds())}, nil
}

func (f *FakeSession) InvokeModule(ctx context.Context, req *modv1.InvokeModuleRequest, _ ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	f.mu.Lock()
	h := f.handlers[req.GetModule()+"."+req.GetMethod()]
	f.mu.Unlock()
	if h == nil {
		return nil, status.Errorf(codes.NotFound, "no fake handler for %s.%s", req.GetModule(), req.GetMethod())
	}
	resp, err := h(ctx, req.GetRequest())
	if err != nil {
		return nil, err
	}
	out, err := anypb.New(resp)
	if err != nil {
		return nil, err
	}
	return &modv1.InvokeModuleResponse{Result: out}, nil
}

// Handle registers a dependency method for InvokeModule.
func (f *FakeSession) Handle(module, method string, fn func(context.Context, *anypb.Any) (proto.Message, error)) {
	f.mu.Lock()
	f.handlers[module+"."+method] = fn
	f.mu.Unlock()
}

// FailSends makes SendPacket fail with err; nil restores success.
func (f *FakeSession) FailSends(err error) {
	f.mu.Lock()
	f.sendErr = err
	f.mu.Unlock()
}

// Sent returns a copy of the packets sent so far.
func (f *FakeSession) Sent() []SentPacket {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SentPacket(nil), f.sent...)
}

// Reset forgets sent packets.
func (f *FakeSession) Reset() {
	f.mu.Lock()
	f.sent = nil
	f.mu.Unlock()
}

// Count returns how many packets with opcode op were sent.
func (f *FakeSession) Count(op uint32) int {
	n := 0
	for _, p := range f.Sent() {
		if p.Opcode == op {
			n++
		}
	}
	return n
}

// Await waits for the first packet with opcode op.
func (f *FakeSession) Await(op uint32, timeout time.Duration) (SentPacket, bool) {
	deadline := time.Now().Add(timeout)
	for {
		for _, p := range f.Sent() {
			if p.Opcode == op {
				return p, true
			}
		}
		if time.Now().After(deadline) {
			return SentPacket{}, false
		}
		time.Sleep(5 * time.Millisecond)
	}
}
