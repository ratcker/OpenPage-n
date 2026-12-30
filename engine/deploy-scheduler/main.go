package main

import (
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/ratcker/OpenPage-n/engine/deploy-scheduler/internal"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

func main() {
	logging.Setup("deploy-scheduler", os.Stderr)
	interval := flag.Duration("interval", 5*time.Second, "интервал между проверками очереди доставок")
	apiTimeout := flag.Duration("api-timeout", 10*time.Second, "тайм-аут HTTP-запросов к Engine и Django")
	renderTimeout := flag.Duration("render-timeout", 30*time.Second, "тайм-аут генерации манифестов Helm")
	gitTimeout := flag.Duration("git-timeout", 90*time.Second, "тайм-аут записи в GitOps или проверки удалённого репозитория")
	flag.Parse()
	if flag.NArg() != 0 || *interval <= 0 || *apiTimeout <= 0 || *renderTimeout <= 0 || *gitTimeout <= 0 {
		slog.Error("Интервалы должны быть положительными, позиционные аргументы не поддерживаются", "event", "config.invalid")
		os.Exit(2)
	}

	if err := deployscheduler.Run(*interval, *apiTimeout, *renderTimeout, *gitTimeout); err != nil {
		slog.Error("Не удалось запустить планировщик", "event", "process.failed", "error", err)
		os.Exit(1)
	}
}
