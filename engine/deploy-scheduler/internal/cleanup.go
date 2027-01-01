package deployscheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

type cleanupWorker interface {
	runStep(context.Context, projectDeletion, string) (bool, error)
}

type projectCleaner struct {
	writer interface {
		DeleteProject(context.Context, string) error
	}
	cluster    kubeCleaner
	ghcr       ghcrCleaner
	gitTimeout time.Duration
	apiTimeout time.Duration
}

func (c projectCleaner) runStep(ctx context.Context, d projectDeletion, step string) (bool, error) {
	id := d.ID
	if !validate.UUID(id) {
		return false, errors.New("некорректный UUID проекта")
	}
	timeout := c.apiTimeout
	if step == "gitops" {
		timeout = c.gitTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch step {
	case "gitops":
		err := c.writer.DeleteProject(ctx, id)
		return err == nil, err
	case "argocd":
		return c.cluster.applicationGone(ctx, id)
	case "namespace":
		return c.cluster.cleanNamespace(ctx, id)
	case "ghcr":
		err := c.ghcr.deletePackages(ctx, id, d.Services)
		return err == nil, err
	default:
		return false, errors.New("неизвестный шаг очистки")
	}
}

func (s scheduler) reconcileDeletions(ctx context.Context) (err error) {
	ctx = logging.WithRequest(ctx, "")
	if s.logger == nil {
		s.logger = slog.Default()
	}
	s.logger = s.logger.With("request_id", logging.RequestID(ctx))
	defer func() { s.logRetry(ctx, err) }()
	items, err := s.engine.deletions(ctx)
	if err != nil {
		return fmt.Errorf("не удалось получить список заявок на удаление проектов: %w", err)
	}
	for _, d := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		step := cleanupSteps[len(d.CompletedSteps)]
		logger := s.logger.With("project_id", d.ID, "step", step)
		if step == "ghcr" {
			// Прогресс Engine уже подтверждает очистку хранилища.
			if err := os.Remove(filepath.Join(s.stateDir, cleanupFile(d.ID))); err != nil && !errors.Is(err, os.ErrNotExist) {
				logger.Warn("Не удалось удалить локальный список томов", "event", "cleanup.state_failed", "error", logging.Cause(err))
			}
		}
		done, err := s.cleanup.runStep(logging.WithProjectLogger(ctx, logger), d, step)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("Не удалось очистить ресурсы проекта, повторим позже", "event", "cleanup.retry", "error", logging.Cause(err))
			}
			continue
		}
		if !done {
			continue
		}
		state, err := s.engine.confirmCleanup(ctx, d, step)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("Не удалось подтвердить очистку, повторим позже", "event", "cleanup.unconfirmed", "error", logging.Cause(err))
			}
			continue
		}
		logger.Info("Этап очистки подтверждён", "event", "cleanup.completed", "status", state.Status)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// После последнего шага проект исчезает из очереди Engine. Django
	// продолжает проверять свои незавершённые удаления и при пустой очереди.
	var result struct {
		OK bool `json:"ok"`
	}
	if err := s.django.request(ctx, http.MethodPost, reconcilePath, nil, &result, true); err != nil {
		return fmt.Errorf("не удалось сверить удаление проектов с Django: %w", err)
	}
	if !result.OK {
		return errors.New("Django не подтвердил сверку удалённых проектов")
	}
	return nil
}
