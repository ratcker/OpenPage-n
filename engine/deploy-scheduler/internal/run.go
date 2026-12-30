package deployscheduler

import (
	"context"
	"errors"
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

func Run(interval, apiTimeout, renderTimeout, gitTimeout time.Duration) error {
	s, err := configureScheduler(apiTimeout, renderTimeout, gitTimeout)
	if err != nil {
		return err
	}
	lock, err := lockScheduler(s.stateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s.logger.Info("Запуск планировщика", "event", "process.starting", "interval", interval, "cleanup", s.cleanup != nil)
	s.run(ctx, interval)
	s.logger.Info("Планировщик остановлен", "event", "process.stopped")
	return nil
}

func configureScheduler(apiTimeout, renderTimeout, gitTimeout time.Duration) (scheduler, error) {
	engineToken, djangoToken := os.Getenv("ENGINE_SCHEDULER_TOKEN"), os.Getenv("DJANGO_SCHEDULER_TOKEN")
	if engineToken == djangoToken {
		return scheduler{}, errors.New("задайте разные значения ENGINE_SCHEDULER_TOKEN и DJANGO_SCHEDULER_TOKEN")
	}
	engine, err := newAPIClient(envDefault("ENGINE_API_URL", "http://127.0.0.1:4444"), engineToken, apiTimeout)
	if err != nil {
		return scheduler{}, fmt.Errorf("ошибка настройки Engine API: %w", err)
	}
	django, err := newAPIClient(os.Getenv("DJANGO_API_URL"), djangoToken, apiTimeout)
	if err != nil {
		return scheduler{}, fmt.Errorf("ошибка настройки API Django: %w", err)
	}
	state := os.Getenv("SCHEDULER_STATE_DIR")
	if state == "" {
		return scheduler{}, errors.New("укажите в SCHEDULER_STATE_DIR постоянный каталог вне рабочей копии репозитория")
	}
	state, err = filepath.Abs(state)
	if err != nil {
		return scheduler{}, errors.New("неверное значение SCHEDULER_STATE_DIR")
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		return scheduler{}, fmt.Errorf("не удалось создать каталог состояния планировщика: %w", err)
	}
	chart := envDefault("SCHEDULER_CHART_DIR", "charts/openpage-app")
	if info, err := os.Stat(filepath.Join(chart, "Chart.yaml")); err != nil || !info.Mode().IsRegular() {
		return scheduler{}, errors.New("в каталоге SCHEDULER_CHART_DIR должен быть файл Chart.yaml")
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
		return scheduler{}, errors.New("GITOPS_EXCLUSIVE_PROJECT_PATHS должен иметь логическое значение")
	}
	writer, err := gitops.New(gitops.Config{
		RepoURL: os.Getenv("GITOPS_REPO_URL"), Branch: os.Getenv("GITOPS_BRANCH"),
		LocalPath: os.Getenv("GITOPS_REPO_DIR"), SSHKeyPath: os.Getenv("GITOPS_SSH_KEY"),
		AuthorName: os.Getenv("GITOPS_AUTHOR_NAME"), AuthorEmail: os.Getenv("GITOPS_AUTHOR_EMAIL"),
	})
	if err != nil {
		return scheduler{}, fmt.Errorf("ошибка настройки GitOps Writer: %w", err)
	}
	repo, err := filepath.Abs(os.Getenv("GITOPS_REPO_DIR"))
	if err != nil {
		return scheduler{}, errors.New("неверное значение GITOPS_REPO_DIR")
	}
	rel, err := filepath.Rel(repo, state)
	if err != nil || filepath.IsLocal(rel) {
		return scheduler{}, errors.New("каталог SCHEDULER_STATE_DIR должен находиться вне рабочей копии репозитория")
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
		return nil, errors.New("для очистки нужны SCHEDULER_CLEANUP_KUBECONFIG и SCHEDULER_GHCR_TOKEN_FILE")
	}
	rawToken, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, errors.New("не удалось прочитать файл с токеном GitHub Packages")
	}
	token := strings.TrimSpace(string(rawToken))
	if token == engineToken || token == djangoToken {
		return nil, errors.New("для GitHub Packages нужен отдельный токен")
	}
	ghcr, err := newAPIClient("https://api.github.com", token, apiTimeout)
	if err != nil {
		return nil, errors.New("некорректный токен GitHub Packages")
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
		return nil, errors.New("не удалось загрузить конфигурацию Kubernetes для планировщика")
	}
	config.Timeout = apiTimeout
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, errors.New("не удалось создать клиент Kubernetes для планировщика")
	}
	return client, nil
}

func envDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
