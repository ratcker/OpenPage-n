package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	gitops "github.com/ratcker/OpenPage-n/engine/gitops-writer"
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

	s, err := configureScheduler(*apiTimeout, *renderTimeout, *gitTimeout)
	if err != nil {
		slog.Error("Deploy Scheduler startup failed", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s.logger.Info("Deploy Scheduler starting", "interval", *interval)
	s.run(ctx, *interval)
	s.logger.Info("Deploy Scheduler stopped")
}

func configureScheduler(apiTimeout, renderTimeout, gitTimeout time.Duration) (scheduler, error) {
	engineToken, djangoToken := os.Getenv("ENGINE_SCHEDULER_TOKEN"), os.Getenv("DJANGO_SCHEDULER_TOKEN")
	if engineToken == djangoToken {
		return scheduler{}, errors.New("set distinct ENGINE_SCHEDULER_TOKEN and DJANGO_SCHEDULER_TOKEN")
	}
	engine, err := newAPIClient(envDefault("ENGINE_API_URL", "http://127.0.0.1:4444"), engineToken, apiTimeout)
	if err != nil {
		return scheduler{}, fmt.Errorf("Engine API configuration: %w", err)
	}
	django, err := newAPIClient(os.Getenv("DJANGO_API_URL"), djangoToken, apiTimeout)
	if err != nil {
		return scheduler{}, fmt.Errorf("Django API configuration: %w", err)
	}
	exclusive, err := strconv.ParseBool(envDefault("GITOPS_EXCLUSIVE_PROJECT_PATHS", "false"))
	if err != nil {
		return scheduler{}, errors.New("GITOPS_EXCLUSIVE_PROJECT_PATHS must be a boolean")
	}
	writer, err := gitops.New(gitops.Config{
		RepoURL: os.Getenv("GITOPS_REPO_URL"), Branch: os.Getenv("GITOPS_BRANCH"),
		LocalPath: os.Getenv("GITOPS_REPO_DIR"), SSHKeyPath: os.Getenv("GITOPS_SSH_KEY"),
		AuthorName: os.Getenv("GITOPS_AUTHOR_NAME"), AuthorEmail: os.Getenv("GITOPS_AUTHOR_EMAIL"),
	})
	if err != nil {
		return scheduler{}, fmt.Errorf("GitOps Writer configuration: %w", err)
	}
	state := os.Getenv("SCHEDULER_STATE_DIR")
	if state == "" {
		return scheduler{}, errors.New("set SCHEDULER_STATE_DIR to a persistent directory outside the checkout")
	}
	state, err = filepath.Abs(state)
	if err != nil {
		return scheduler{}, errors.New("invalid SCHEDULER_STATE_DIR")
	}
	repo, err := filepath.Abs(os.Getenv("GITOPS_REPO_DIR"))
	if err != nil {
		return scheduler{}, errors.New("invalid GITOPS_REPO_DIR")
	}
	for path := state; ; path = filepath.Dir(path) {
		if path == repo {
			return scheduler{}, errors.New("SCHEDULER_STATE_DIR must be outside the checkout")
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		return scheduler{}, fmt.Errorf("create scheduler state directory: %w", err)
	}
	chart := envDefault("SCHEDULER_CHART_DIR", "charts/openpage-app")
	if info, err := os.Stat(filepath.Join(chart, "Chart.yaml")); err != nil || !info.Mode().IsRegular() {
		return scheduler{}, errors.New("SCHEDULER_CHART_DIR must contain Chart.yaml")
	}
	return scheduler{engine: engine, django: django, writer: writer, chart: chart, stateDir: state,
		renderTimeout: renderTimeout, gitTimeout: gitTimeout, exclusiveProjectPaths: exclusive,
		logger: slog.Default()}, nil
}

func envDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
