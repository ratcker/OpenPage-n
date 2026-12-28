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
	kubeconfig := flag.String("kubeconfig", "", "kubeconfig path (defaults to KUBECONFIG, in-cluster config or ~/.kube/config)")
	interval := flag.Duration("interval", 5*time.Second, "time between reconciliation attempts")
	apiTimeout := flag.Duration("api-timeout", 10*time.Second, "Engine API request timeout")
	kubeTimeout := flag.Duration("kube-timeout", 10*time.Second, "Kubernetes API request timeout")
	flag.Parse()
	if flag.NArg() != 0 || *interval <= 0 || *apiTimeout <= 0 || *kubeTimeout <= 0 {
		slog.Error("Интервалы должны быть положительными, позиционные аргументы не поддерживаются")
		os.Exit(2)
	}

	if err := ciadapter.Run(*kubeconfig, *interval, *apiTimeout, *kubeTimeout); err != nil {
		slog.Error("Не удалось запустить адаптер CI", "error", err)
		os.Exit(1)
	}
}
