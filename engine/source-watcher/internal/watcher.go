package watcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

// Run перед каждым обходом получает актуальное состояние проектов из Engine API.
func Run(ctx context.Context, api *Client, interval, gitTimeout time.Duration, once bool, logger *slog.Logger) error {
	if interval <= 0 {
		return errors.New("интервал должен быть больше нуля")
	}
	if gitTimeout <= 0 {
		return errors.New("тайм-аут Git должен быть больше нуля")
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
	ctx = logging.WithRequest(ctx, "")
	logger = logger.With("request_id", logging.RequestID(ctx))
	start := time.Now()
	projects, err := api.projects(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logger.Error("Не удалось получить список проектов", "event", "source.list_failed", "error", err)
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
			projectLog.Error("Не удалось проверить проект", "event", "source.check_failed", "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	logger.Debug("Обход завершён", "event", "source.poll_finished", "projects", len(projects), "failed", failed, "duration", time.Since(start))
	return firstErr
}

func checkProject(ctx context.Context, api *Client, p project, gitTimeout time.Duration, logger *slog.Logger) error {
	if p.ID == "" || p.ObservedRevision == nil || *p.ObservedRevision < 0 {
		return errors.New("Engine API вернул некорректное состояние проекта")
	}
	if p.ObservedSHA != nil && !validate.SHA(*p.ObservedSHA) {
		return errors.New("Engine API вернул некорректный SHA отслеживаемой ревизии")
	}

	checkCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	sha, err := RemoteSHA(checkCtx, p.RepoURL)
	cancel()
	if err != nil {
		return fmt.Errorf("не удалось проверить HEAD в Git: %w", err)
	}
	if p.ObservedSHA != nil && sha == *p.ObservedSHA {
		return nil
	}
	// При конфликте ревизий дождёмся нового обхода. Событие фиксируем только после ответа API.
	if err := api.observe(ctx, p, sha); err != nil {
		return fmt.Errorf("не удалось передать данные о ревизии: %w", err)
	}

	logger = logger.With("sha", sha, "previous_revision", *p.ObservedRevision)
	if p.ObservedSHA == nil {
		logger.Info("Зафиксирована первая ревизия", "event", "source.initial")
	} else {
		logger.Info("Ветка обновлена", "event", "source.changed", "previous_sha", *p.ObservedSHA,
			"detected_at", time.Now().Format(time.RFC3339))
	}
	return nil
}
