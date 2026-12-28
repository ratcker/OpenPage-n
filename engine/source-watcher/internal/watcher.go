package watcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

// Run перед каждым обходом получает актуальное состояние проектов из Engine API.
func Run(ctx context.Context, api *Client, interval, gitTimeout time.Duration, once bool, logger *slog.Logger) error {
	if interval <= 0 {
		return errors.New("interval must be greater than zero")
	}
	if gitTimeout <= 0 {
		return errors.New("Git timeout must be greater than zero")
	}
	for ctx.Err() == nil {
		err := poll(ctx, api, gitTimeout, logger)
		if ctx.Err() != nil {
			return nil
		}
		if once {
			return err
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
	return nil
}

func poll(ctx context.Context, api *Client, gitTimeout time.Duration, logger *slog.Logger) error {
	start := time.Now()
	projects, err := api.projects(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logger.Error("Не удалось получить список проектов", "error", err)
		}
		return err
	}

	var firstErr error
	failed := 0
	for _, p := range projects {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		projectLog := logger
		if validate.UUID(p.ID) {
			projectLog = logger.With("project_id", p.ID)
		}
		if err := checkProject(ctx, api, p, gitTimeout, projectLog); err != nil && ctx.Err() == nil {
			failed++
			projectLog.Error("Не удалось проверить проект", "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	logger.Debug("Обход завершён", "projects", len(projects), "failed", failed, "duration", time.Since(start))
	return firstErr
}

func checkProject(ctx context.Context, api *Client, p project, gitTimeout time.Duration, logger *slog.Logger) error {
	if p.ID == "" || p.ObservedRevision == nil || *p.ObservedRevision < 0 {
		return errors.New("invalid project state from Engine API")
	}
	if p.ObservedSHA != nil && !validate.SHA(*p.ObservedSHA) {
		return errors.New("invalid observed SHA from Engine API")
	}

	checkCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	sha, err := RemoteSHA(checkCtx, p.RepoURL)
	cancel()
	if err != nil {
		return fmt.Errorf("check Git HEAD: %w", err)
	}
	if p.ObservedSHA != nil && sha == *p.ObservedSHA {
		return nil
	}
	// При конфликте ревизий дождёмся нового обхода. Событие фиксируем только после ответа API.
	if err := api.observe(ctx, p, sha); err != nil {
		return fmt.Errorf("send observation: %w", err)
	}

	logger = logger.With("sha", sha, "previous_revision", *p.ObservedRevision)
	if p.ObservedSHA == nil {
		logger.Info("Зафиксирована первая ревизия", "event", "initial")
	} else {
		logger.Info("Ветка обновлена", "event", "changed", "previous_sha", *p.ObservedSHA,
			"detected_at", time.Now().Format(time.RFC3339))
	}
	return nil
}
