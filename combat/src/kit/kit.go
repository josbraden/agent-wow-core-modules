// Code synced from shared/src/kit by scripts/sync.sh. DO NOT EDIT.

// Package kit holds the runtime pieces every core module shares: the agent-wow
// socket server, inter-module calls, error hygiene, jobs, and event logs.
package kit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// Serve runs a module until ctx ends, on the sockets agent-wow supplies.
// register attaches services and may return a cleanup function.
func Serve(ctx context.Context, register func(*grpc.Server, modv1.SessionClient) (func(), error)) error {
	moduleSocket, sessionSocket := os.Getenv("AGENT_WOW_MODULE_SOCKET"), os.Getenv("AGENT_WOW_SESSION_SOCKET")
	if moduleSocket == "" || sessionSocket == "" {
		return errors.New("AGENT_WOW_MODULE_SOCKET and AGENT_WOW_SESSION_SOCKET must be set by agent-wow")
	}
	listener, err := net.Listen("unix", moduleSocket)
	if err != nil {
		return err
	}
	defer listener.Close()
	// agent-wow isolates this directory; the host must reach the container's socket.
	if err := os.Chmod(moduleSocket, 0666); err != nil {
		return err
	}
	// Retries stay disabled: SendPacket must never be repeated automatically.
	conn, err := grpc.NewClient("unix://"+sessionSocket,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(grpc.MaxRetryRPCBufferSize(0)),
	)
	if err != nil {
		return err
	}
	defer conn.Close()
	server := grpc.NewServer()
	defer server.Stop()
	cleanup, err := register(server, modv1.NewSessionClient(conn))
	if err != nil {
		return err
	}
	if cleanup != nil {
		defer cleanup()
	}
	healthy := health.NewServer()
	grpc_health_v1.RegisterHealthServer(server, healthy)
	healthy.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	stop := context.AfterFunc(ctx, server.Stop)
	defer stop()
	if err := server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// Identity is the session and character agent-wow started the module for.
type Identity struct {
	Module, SessionID, CharacterName, RealmName string
	CharacterGUID                               uint64
	RealmID                                     uint32
}

// IdentityFromEnv reads the AGENT_WOW_* environment variables.
func IdentityFromEnv() Identity {
	guid, _ := strconv.ParseUint(os.Getenv("AGENT_WOW_CHARACTER_GUID"), 10, 64)
	realm, _ := strconv.ParseUint(os.Getenv("AGENT_WOW_REALM_ID"), 10, 32)
	return Identity{
		Module: os.Getenv("AGENT_WOW_MODULE_NAME"), SessionID: os.Getenv("AGENT_WOW_SESSION_ID"),
		CharacterName: os.Getenv("AGENT_WOW_CHARACTER_NAME"), RealmName: os.Getenv("AGENT_WOW_REALM_NAME"),
		CharacterGUID: guid, RealmID: uint32(realm),
	}
}

// Safe keeps a module from returning codes.Unavailable, which agent-wow treats
// as a dead module that ends the whole session, and gives plain errors a code.
func Safe(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	st, ok := status.FromError(err)
	if !ok {
		return status.Error(codes.Internal, err.Error())
	}
	if st.Code() == codes.Unavailable {
		return status.Error(codes.Aborted, "upstream unavailable: "+st.Message())
	}
	return err
}

// Call invokes a method of a dependency listed under requires in module.yaml.
func Call(ctx context.Context, session modv1.SessionClient, module, method string, req, resp proto.Message) error {
	in, err := anypb.New(req)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	out, err := session.InvokeModule(ctx, &modv1.InvokeModuleRequest{Module: module, Method: method, Request: in})
	if err != nil {
		return Safe(err)
	}
	if err := out.GetResult().UnmarshalTo(resp); err != nil {
		return status.Errorf(codes.Internal, "%s.%s returned %s: %v", module, method, out.GetResult().GetTypeUrl(), err)
	}
	return nil
}

// Recover logs a panic instead of crashing. Defer it in packet handlers, where
// a returned error or a crash would end the agent-wow session.
func Recover(log *Log, where string) {
	if r := recover(); r != nil {
		log.Add("module_error", fmt.Sprintf("%s panicked: %v", where, r))
	}
}

// Millis converts a request duration, applying a default and an upper bound.
func Millis(ms uint32, def, max time.Duration) time.Duration {
	d := time.Duration(ms) * time.Millisecond
	if d <= 0 {
		d = def
	}
	return min(d, max)
}
