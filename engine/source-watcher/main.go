package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
	watcher "github.com/ratcker/OpenPage-n/engine/source-watcher/internal"
)

func main() {
	logging.Setup("source-watcher", os.Stdout)
	config, err := parseCLI(os.Args[1:])
	if err != nil {
		slog.Error("Неверные параметры запуска", "event", "config.invalid")
		os.Exit(2)
	}

	apiURL := os.Getenv("ENGINE_API_URL")
	if apiURL == "" {
		apiURL = "http://127.0.0.1:4444"
	}
	api, err := watcher.NewClient(apiURL, os.Getenv("ENGINE_WATCHER_TOKEN"))
	if err != nil {
		slog.Error("Не удалось настроить клиент Engine API", "event", "process.failed", "error", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := slog.Default()
	logger.Info("Запуск наблюдения за проектами", "event", "process.starting", "interval", config.interval, "timeout", config.timeout, "once", config.once)
	if err := watcher.Run(ctx, api, config.interval, config.timeout, config.once, logger); err != nil {
		os.Exit(1)
	}
	logger.Info("Наблюдение остановлено", "event", "process.stopped")
}
