package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	interactv1 "agentwow-core/interact/src/api/interactv1"
	"agentwow-core/interact/src/kit"
	"agentwow-core/interact/src/service"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	id := kit.IdentityFromEnv()
	err := kit.Serve(ctx, func(s *grpc.Server, session modv1.SessionClient) (func(), error) {
		svc := service.New(ctx, session, id.CharacterGUID)
		interactv1.RegisterInteractServer(s, svc)
		return svc.Close, nil
	})
	if err != nil {
		slog.Error("module stopped", "error", err)
		os.Exit(1)
	}
}
