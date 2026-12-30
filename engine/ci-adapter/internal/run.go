package ciadapter

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
)

func Run(kubeconfig string, interval, apiTimeout, kubeTimeout time.Duration) error {
	baseURL := os.Getenv("ENGINE_API_URL")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:4444"
	}
	engine, err := newEngineClient(baseURL, os.Getenv("ENGINE_CI_TOKEN"), apiTimeout)
	if err != nil {
		return err
	}
	engine.localRegistry = os.Getenv("CI_LOCAL_REGISTRY")
	if engine.localRegistry != "" {
		if err := checkLocalRegistry(engine.localRegistry); err != nil {
			return err
		}
	}
	// Без подходящего kubeconfig библиотека client-go использует сервисную учётную запись Pod.
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return errors.New("не удалось загрузить конфигурацию Kubernetes")
	}
	config.Timeout = kubeTimeout
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return errors.New("не удалось создать клиент Kubernetes")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.Default()
	logs, err := newDiagnostics(config, client)
	if err != nil {
		return errors.New("не удалось настроить чтение журналов CI")
	}
	a := adapter{engine: engine, logger: logger, diagnostics: logs}
	if engine.localRegistry == "" {
		a.runs = client.Resource(pipelineRuns).Namespace(namespace)
		a.pvcs = client.Resource(volumeClaims).Namespace(namespace)
	} else {
		a.runs = client.Resource(buildPods).Namespace(namespace)
		logger.Info("Локальная сборка в Pod включена", "event", "build.local_enabled")
	}
	logger.Info("Запуск адаптера CI", "event", "process.starting", "namespace", namespace, "interval", interval)
	a.run(ctx, interval)
	logger.Info("Адаптер CI остановлен", "event", "process.stopped")
	return nil
}
