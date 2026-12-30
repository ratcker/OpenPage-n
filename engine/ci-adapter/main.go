package main

import (
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/ratcker/OpenPage-n/engine/ci-adapter/internal"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

func main() {
	logging.Setup("ci-adapter", os.Stdout)
	kubeconfig := flag.String("kubeconfig", "", "путь к kubeconfig (по умолчанию KUBECONFIG, конфигурация внутри кластера или ~/.kube/config)")
	interval := flag.Duration("interval", 5*time.Second, "интервал между проверками состояния сборок")
	apiTimeout := flag.Duration("api-timeout", 10*time.Second, "тайм-аут запроса к Engine API")
	kubeTimeout := flag.Duration("kube-timeout", 10*time.Second, "тайм-аут запроса к API Kubernetes")
	flag.Parse()
	if flag.NArg() != 0 || *interval <= 0 || *apiTimeout <= 0 || *kubeTimeout <= 0 {
		slog.Error("Интервалы должны быть положительными, позиционные аргументы не поддерживаются", "event", "config.invalid")
		os.Exit(2)
	}

	if err := ciadapter.Run(*kubeconfig, *interval, *apiTimeout, *kubeTimeout); err != nil {
		slog.Error("Не удалось запустить адаптер CI", "event", "process.failed", "error", err)
		os.Exit(1)
	}
}
