// Command campaign-manager serves the website people manage campaigns on,
// and keeps campaigns' authentik groups in line with the role table. See the
// README.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pixil98/campaign-manager/cmd/campaign-manager/command"
)

const logKeyError = "error"

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := command.Run(ctx, os.LookupEnv); err != nil {
		slog.Error("campaign-manager stopped", logKeyError, err)
		return 1
	}
	return 0
}
