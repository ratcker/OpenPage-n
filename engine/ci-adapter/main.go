package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
)

func main() {
	kubeconfig := flag.String("kubeconfig", "", "kubeconfig path (defaults to KUBECONFIG, in-cluster config or ~/.kube/config)")
	interval := flag.Duration("interval", 5*time.Second, "time between reconciliation attempts")
	apiTimeout := flag.Duration("api-timeout", 10*time.Second, "Engine API request timeout")
	kubeTimeout := flag.Duration("kube-timeout", 10*time.Second, "Kubernetes API request timeout")
	flag.Parse()
	if flag.NArg() != 0 || *interval <= 0 || *apiTimeout <= 0 || *kubeTimeout <= 0 {
		slog.Error("expected positive durations and no positional arguments")
		os.Exit(2)
	}

	if err := run(*kubeconfig, *interval, *apiTimeout, *kubeTimeout); err != nil {
		slog.Error("CI Adapter startup failed", "error", err)
		os.Exit(1)
	}
}

func run(kubeconfig string, interval, apiTimeout, kubeTimeout time.Duration) error {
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
	// client-go falls back to the service account when no usable kubeconfig is set.
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return errors.New("could not load Kubernetes configuration")
	}
	config.Timeout = kubeTimeout
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return errors.New("could not initialize Kubernetes client")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	a := adapter{engine: engine, logger: logger}
	if engine.localRegistry == "" {
		a.runs = client.Resource(pipelineRuns).Namespace(namespace)
		a.pvcs = client.Resource(volumeClaims).Namespace(namespace)
	} else {
		a.runs = client.Resource(buildPods).Namespace(namespace)
		logger.Info("Local Pod builds enabled", "registry", engine.localRegistry)
	}
	logger.Info("CI Adapter starting", "namespace", namespace, "interval", interval)
	a.run(ctx, interval)
	logger.Info("CI Adapter stopped")
	return nil
}
