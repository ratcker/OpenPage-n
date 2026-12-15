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
	"strings"
	"syscall"
	"time"

	gitops "github.com/ratcker/OpenPage-n/engine/gitops-writer"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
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
	lock, err := lockScheduler(s.stateDir)
	if err != nil {
		slog.Error("Deploy Scheduler startup failed", "error", err)
		os.Exit(1)
	}
	defer lock.Close()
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
	state := os.Getenv("SCHEDULER_STATE_DIR")
	if state == "" {
		return scheduler{}, errors.New("set SCHEDULER_STATE_DIR to a persistent directory outside the checkout")
	}
	state, err = filepath.Abs(state)
	if err != nil {
		return scheduler{}, errors.New("invalid SCHEDULER_STATE_DIR")
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		return scheduler{}, fmt.Errorf("create scheduler state directory: %w", err)
	}
	chart := envDefault("SCHEDULER_CHART_DIR", "charts/openpage-app")
	if info, err := os.Stat(filepath.Join(chart, "Chart.yaml")); err != nil || !info.Mode().IsRegular() {
		return scheduler{}, errors.New("SCHEDULER_CHART_DIR must contain Chart.yaml")
	}
	s := scheduler{engine: engine, django: django, chart: chart, stateDir: state,
		renderTimeout: renderTimeout, gitTimeout: gitTimeout, logger: slog.Default()}
	if path := os.Getenv("SCHEDULER_LOCAL_KUBECONFIG"); path != "" {
		client, err := schedulerKubeClient(path, apiTimeout)
		if err != nil {
			return scheduler{}, err
		}
		cluster := localCluster{client: client}
		s.writer, s.cleanup, s.exclusiveProjectPaths = cluster, cluster, true
		return s, nil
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
	repo, err := filepath.Abs(os.Getenv("GITOPS_REPO_DIR"))
	if err != nil {
		return scheduler{}, errors.New("invalid GITOPS_REPO_DIR")
	}
	rel, err := filepath.Rel(repo, state)
	if err != nil || filepath.IsLocal(rel) {
		return scheduler{}, errors.New("SCHEDULER_STATE_DIR must be outside the checkout")
	}
	s.cleanup, err = configureCleanup(writer, state, apiTimeout, gitTimeout, engineToken, djangoToken)
	if err != nil {
		return scheduler{}, err
	}
	s.writer, s.exclusiveProjectPaths = writer, exclusive
	return s, nil
}

func configureCleanup(writer *gitops.Writer, state string, apiTimeout, gitTimeout time.Duration, engineToken, djangoToken string) (cleanupWorker, error) {
	kubeconfig := os.Getenv("SCHEDULER_CLEANUP_KUBECONFIG")
	tokenFile := os.Getenv("SCHEDULER_GHCR_TOKEN_FILE")
	if kubeconfig == "" && tokenFile == "" {
		return nil, nil
	}
	if kubeconfig == "" || tokenFile == "" {
		return nil, errors.New("cleanup requires SCHEDULER_CLEANUP_KUBECONFIG and SCHEDULER_GHCR_TOKEN_FILE")
	}
	rawToken, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, errors.New("could not read GitHub Packages token file")
	}
	token := strings.TrimSpace(string(rawToken))
	if token == engineToken || token == djangoToken {
		return nil, errors.New("GitHub Packages must have a separate token")
	}
	ghcr, err := newAPIClient("https://api.github.com", token, apiTimeout)
	if err != nil {
		return nil, errors.New("invalid GitHub Packages token")
	}
	client, err := schedulerKubeClient(kubeconfig, apiTimeout)
	if err != nil {
		return nil, err
	}
	return projectCleaner{writer: writer, cluster: kubeCleaner{client: client, stateDir: state},
		ghcr: ghcrCleaner{api: ghcr}, gitTimeout: gitTimeout, apiTimeout: apiTimeout}, nil
}

func schedulerKubeClient(kubeconfig string, apiTimeout time.Duration) (dynamic.Interface, error) {
	config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return nil, errors.New("could not load Scheduler Kubernetes configuration")
	}
	config.Timeout = apiTimeout
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, errors.New("could not initialize Scheduler Kubernetes client")
	}
	return client, nil
}

func lockScheduler(stateDir string) (*os.File, error) {
	path := filepath.Join(stateDir, "scheduler.lock")
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, errors.New("could not open Scheduler state lock")
	}
	file := os.NewFile(uintptr(fd), path)
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("Scheduler state lock must be a regular file")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("Scheduler state directory is already locked or cannot be locked")
	}
	return file, nil
}

func envDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
