package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	agentv1 "agentwow-core/agent/src/api/agentv1"
	"agentwow-core/agent/src/kit"
	"agentwow-core/agent/src/service"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := kit.Serve(ctx, func(s *grpc.Server, session modv1.SessionClient) (func(), error) {
		agentv1.RegisterAgentServer(s, service.New(session))
		return nil, nil
	})
	if err != nil {
		slog.Error("module stopped", "error", err)
		os.Exit(1)
	}
}
