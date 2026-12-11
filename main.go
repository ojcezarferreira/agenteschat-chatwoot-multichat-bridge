// Command agenteschat-chatwoot-bridge links Chatwoot inboxes to agentes.chat agents.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := app.Run(ctx, os.Args[1:], os.Getenv, os.Stderr)
	stop()
	os.Exit(code)
}
