package deployscheduler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

type cleanupWorker interface {
	runStep(context.Context, string, string) (bool, error)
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

func (c projectCleaner) runStep(ctx context.Context, id, step string) (bool, error) {
	if !validate.UUID(id) {
		return false, errors.New("invalid project UUID")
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
		err := c.ghcr.deletePackages(ctx, id)
		return err == nil, err
	default:
		return false, errors.New("unknown cleanup step")
	}
}

func (s scheduler) reconcileDeletions(ctx context.Context) error {
	items, err := s.engine.deletions(ctx)
	if err != nil {
		return fmt.Errorf("list project deletions: %w", err)
	}
	for _, d := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		step := cleanupSteps[len(d.CompletedSteps)]
		if step == "ghcr" {
			// Прогресс Engine уже подтверждает очистку хранилища.
			if err := os.Remove(filepath.Join(s.stateDir, cleanupFile(d.ID))); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.logger.Warn("could not remove local storage inventory", "project", d.ID)
			}
		}
		done, err := s.cleanup.runStep(ctx, d.ID, step)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.Warn("project cleanup will retry", "project", d.ID, "step", step, "error", err)
			}
			continue
		}
		if !done {
			continue
		}
		state, err := s.engine.confirmCleanup(ctx, d, step)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.Warn("cleanup confirmation will retry", "project", d.ID, "step", step, "error", err)
			}
			continue
		}
		s.logger.Info("cleanup step confirmed", "project", d.ID, "step", step, "status", state.Status)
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
		return fmt.Errorf("reconcile Django project deletions: %w", err)
	}
	if !result.OK {
		return errors.New("Django did not confirm deletion reconciliation")
	}
	return nil
}
