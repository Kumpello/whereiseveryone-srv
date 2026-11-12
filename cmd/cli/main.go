// Command cli provides administrative tasks and log browsing.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"whereiseveryone/cmd/cli/commands"
	"whereiseveryone/pkg/logger"
	"whereiseveryone/pkg/timer"
)

func main() {
	os.Exit(runCLI())
}

func runCLI() int {
	appCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := logger.NewLogger()
	utcTimer := timer.NewUTCTimer()

	cmd := commands.NewCommandApp(log, utcTimer)
	if err := cmd.ExecuteContext(appCtx); err != nil {
		if appCtx.Err() != nil {
			return 0
		}
		log.Errorf("executing command: %s", err.Error())
		return 1
	}
	return 0
}
