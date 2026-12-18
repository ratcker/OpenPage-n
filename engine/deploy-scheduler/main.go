package main

import (
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/ratcker/OpenPage-n/engine/deploy-scheduler/internal"
)

func main() {
	interval := flag.Duration("interval", 5*time.Second, "time between delivery polls")
	apiTimeout := flag.Duration("api-timeout", 10*time.Second, "timeout for Engine and Django HTTP requests")
	renderTimeout := flag.Duration("render-timeout", 30*time.Second, "Helm rendering timeout")
	gitTimeout := flag.Duration("git-timeout", 90*time.Second, "timeout for a GitOps write or remote check")
	flag.Parse()
	if flag.NArg() != 0 || *interval <= 0 || *apiTimeout <= 0 || *renderTimeout <= 0 || *gitTimeout <= 0 {
		slog.Error("expected positive durations and no positional arguments")
		os.Exit(2)
	}

	if err := deployscheduler.Run(*interval, *apiTimeout, *renderTimeout, *gitTimeout); err != nil {
		slog.Error("Deploy Scheduler startup failed", "error", err)
		os.Exit(1)
	}
}
