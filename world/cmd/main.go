package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	worldv1 "agentwow-core/world/src/api/worldv1"
	"agentwow-core/world/src/kit"
	"agentwow-core/world/src/service"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	id := kit.IdentityFromEnv()
	err := kit.Serve(ctx, func(s *grpc.Server, session modv1.SessionClient) (func(), error) {
		svc := service.New(ctx, session, id)
		worldv1.RegisterWorldServer(s, svc)
		return svc.Close, nil
	})
	if err != nil {
		slog.Error("module stopped", "error", err)
		os.Exit(1)
	}
}
