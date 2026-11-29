package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/xchacha20-poly1305/anskills/cmd"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := cmd.Execute(ctx); err != nil {
		os.Exit(1)
	}
}
