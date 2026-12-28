package deployscheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
	"k8s.io/apimachinery/pkg/util/wait"
)

type publicationWriter interface {
	Write(context.Context, string, []generator.Manifest) error
	MatchesRemote(context.Context, string, []generator.Manifest) (bool, error)
}

type scheduler struct {
	engine, django            *apiClient
	writer                    publicationWriter
	cleanup                   cleanupWorker
	chart, stateDir           string
	renderTimeout, gitTimeout time.Duration
	exclusiveProjectPaths     bool
	logger                    *slog.Logger
}

func (s scheduler) run(ctx context.Context, interval time.Duration) {
	if s.cleanup != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.poll(ctx, interval, s.reconcileDeletions)
		}()
		defer func() { <-done }()
	}
	s.poll(ctx, interval, s.reconcile)
}

func (s scheduler) poll(ctx context.Context, interval time.Duration, reconcile func(context.Context) error) {
	wait.UntilWithContext(ctx, func(ctx context.Context) {
		if err := reconcile(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("Планировщик повторит операцию при следующем опросе", "error", err)
		}
	}, interval)
}

func (s scheduler) deliveryLogger(d delivery) *slog.Logger {
	return s.logger.With("project_id", d.ProjectID, "delivery_id", d.ID, "attempt", d.Attempts, "attempt_id", d.AttemptID)
}

func (s scheduler) reconcile(ctx context.Context) error {
	items, err := s.engine.deliveries(ctx)
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}
	// Пока не выяснили исход прошлой публикации, нельзя перезаписывать её манифесты.
	for _, d := range items {
		if d.Status == "publishing" {
			s.logger = s.deliveryLogger(d)
			return s.recover(ctx, d)
		}
	}
	if len(items) == 0 {
		return nil
	}
	d := items[0]
	if d.Attempts == math.MaxInt64 {
		return errors.New("delivery attempt counter exhausted")
	}
	id, err := newAttemptID()
	if err != nil {
		return err
	}
	started, err := s.engine.patch(ctx, d, deliveryPatch{Status: "publishing", Attempt: d.Attempts + 1, AttemptID: id})
	if err != nil {
		return fmt.Errorf("start delivery %s: %w", d.ID, err)
	}
	s.logger = s.deliveryLogger(started)
	if started.Status != "publishing" {
		s.logger.Info("Доставка пропущена", "status", started.Status)
		return nil
	}
	s.logger.Info("Доставка начата", "config_revision", started.ConfigRevision)
	return s.prepareAndPublish(ctx, started, nil)
}

func (s scheduler) recover(ctx context.Context, d delivery) error {
	manifests, err := s.loadAttempt(d)
	if err != nil {
		return fmt.Errorf("read saved manifests for %s: %w", d.ID, err)
	}
	hadSaved := manifests != nil
	s.logger.Info("Восстановление доставки", "saved_manifests", hadSaved)
	if !hadSaved {
		var pg *postgresSettings
		if d.Config.PostgreSQL.Enabled {
			auth, err := s.django.authorize(ctx, d)
			if err != nil || auth.PostgreSQL == nil {
				return s.finish(ctx, d, "pending", "Django PostgreSQL configuration unavailable", false)
			}
			pg = auth.PostgreSQL
		}
		manifests, err = s.render(ctx, d, pg)
		if err != nil {
			return s.finish(ctx, d, "pending", "could not reconstruct release manifests", false)
		}
	}
	matches, err := s.matchesRemote(ctx, d, manifests)
	if err != nil {
		return fmt.Errorf("check remote publication for %s: %w", d.ID, err)
	}
	if matches {
		return s.finish(ctx, d, "published", "", false)
	}

	d, err = s.refresh(ctx, d)
	if err != nil || d.Status != "publishing" {
		return err
	}
	if !d.IsCurrent {
		return s.resolveMismatch(ctx, d, manifests)
	}
	if !d.ProjectEnabled {
		return s.finish(ctx, d, "pending", "project is disabled", hadSaved && !s.exclusiveProjectPaths)
	}
	if !hadSaved {
		// Запись ещё не начиналась. Перед публикацией заново проверим разрешение и настройки.
		manifests = nil
	}
	return s.prepareAndPublish(ctx, d, manifests)
}

func (s scheduler) prepareAndPublish(ctx context.Context, d delivery, saved []generator.Manifest) error {
	auth, err := s.django.authorize(ctx, d)
	requireCurrent := saved != nil && !s.exclusiveProjectPaths
	if err != nil {
		return s.finish(ctx, d, "pending", "Django authorization unavailable", requireCurrent)
	}
	if !*auth.Allowed {
		return s.finish(ctx, d, "pending", "Django did not authorize deployment", requireCurrent)
	}
	if d.Config.PostgreSQL.Enabled && auth.PostgreSQL == nil {
		return s.finish(ctx, d, "pending", "Django PostgreSQL configuration unavailable", requireCurrent)
	}
	manifests := saved
	if manifests == nil {
		manifests, err = s.render(ctx, d, auth.PostgreSQL)
		if err != nil {
			s.logger.Warn("Не удалось подготовить манифесты", "error", err)
			return s.finish(ctx, d, "pending", "release manifests could not be prepared", false)
		}
		if err := s.saveAttempt(d, manifests); err != nil {
			s.logger.Warn("Не удалось сохранить манифесты", "error", err)
			return s.finish(ctx, d, "pending", "release manifests could not be saved", false)
		}
	}
	// Пока готовились манифесты, проект могли отключить или обновить. Повторный PATCH проверяет ту же попытку.
	d, err = s.refresh(ctx, d)
	if err != nil || d.Status != "publishing" {
		return err
	}
	if !d.IsCurrent {
		matches, err := s.matchesRemote(ctx, d, manifests)
		if err != nil {
			return fmt.Errorf("check stale publication for %s: %w", d.ID, err)
		}
		if matches {
			return s.finish(ctx, d, "published", "", false)
		}
		if saved == nil {
			// Новые манифесты мы ещё не публиковали, поэтому устаревшую попытку можно завершить.
			return s.finish(ctx, d, "superseded", "", false)
		}
		return s.resolveMismatch(ctx, d, manifests)
	}
	if !d.ProjectEnabled {
		return s.finish(ctx, d, "pending", "project is disabled", requireCurrent)
	}

	return s.publish(ctx, d, manifests)
}

func (s scheduler) publish(ctx context.Context, d delivery, manifests []generator.Manifest) error {
	writeCtx, cancel := context.WithTimeout(ctx, s.gitTimeout)
	err := s.writer.Write(writeCtx, d.ProjectID, manifests)
	cancel()
	if err == nil {
		return s.finish(ctx, d, "published", "", false)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	s.logger.Warn("Публикация не подтверждена, проверяем манифесты", "error", err)
	matches, err := s.matchesRemote(ctx, d, manifests)
	if err != nil {
		return fmt.Errorf("check ambiguous publication for %s: %w", d.ID, err)
	}
	if matches {
		return s.finish(ctx, d, "published", "", false)
	}
	d, err = s.refresh(ctx, d)
	if err != nil || d.Status != "publishing" {
		return err
	}
	if !d.IsCurrent {
		return s.resolveMismatch(ctx, d, manifests)
	}
	return s.finish(ctx, d, "pending", "release publication failed", !s.exclusiveProjectPaths)
}

func (s scheduler) resolveMismatch(ctx context.Context, d delivery, manifests []generator.Manifest) error {
	if s.exclusiveProjectPaths {
		return s.finish(ctx, d, "superseded", "", false)
	}
	// Следующая доставка заменит attempt.json. Оставим копию для ручной проверки
	// на случай, если предыдущая публикация прошла, но ответ потерялся.
	name := "review-" + d.ID + "-" + d.AttemptID + ".json"
	record := savedAttempt{d.ID, d.Attempts, d.AttemptID, manifests}
	if err := saveState(s.stateDir, name, record); err != nil {
		return fmt.Errorf("archive ambiguous delivery %s: %w", d.ID, err)
	}
	s.logger.Warn("Исход публикации нужно проверить вручную", "record", name)
	return s.finish(ctx, d, "review", "", false)
}

func (s scheduler) refresh(ctx context.Context, d delivery) (delivery, error) {
	result, err := s.engine.patch(ctx, d, deliveryPatch{Status: "publishing", Attempt: d.Attempts, AttemptID: d.AttemptID})
	if err != nil {
		return delivery{}, fmt.Errorf("recheck delivery %s: %w", d.ID, err)
	}
	return result, nil
}

func (s scheduler) finish(ctx context.Context, d delivery, status, message string, requireCurrent bool) error {
	patch := deliveryPatch{Status: status, Attempt: d.Attempts, AttemptID: d.AttemptID,
		LastError: message, RequireCurrent: requireCurrent}
	if status == "pending" {
		next := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
		patch.NextAttemptAt = &next
	}
	result, err := s.engine.patch(ctx, d, patch)
	if err != nil {
		return fmt.Errorf("record delivery %s as %s: %w", d.ID, status, err)
	}
	if result.Status == "pending" {
		s.logger.Warn("Доставка отложена", "status", result.Status, "reason", message, "next_attempt_at", patch.NextAttemptAt)
	} else {
		s.logger.Info("Доставка завершена", "status", result.Status)
	}
	return nil
}

func (s scheduler) render(ctx context.Context, d delivery, pg *postgresSettings) ([]generator.Manifest, error) {
	renderCtx, cancel := context.WithTimeout(ctx, s.renderTimeout)
	defer cancel()
	return renderDelivery(renderCtx, s.chart, d, pg)
}

func (s scheduler) matchesRemote(ctx context.Context, d delivery, manifests []generator.Manifest) (bool, error) {
	gitCtx, cancel := context.WithTimeout(ctx, s.gitTimeout)
	defer cancel()
	return s.writer.MatchesRemote(gitCtx, d.ProjectID, manifests)
}
