package deployscheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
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
			wait.UntilWithContext(ctx, func(ctx context.Context) { _ = s.reconcileDeletions(ctx) }, interval)
		}()
		defer func() { <-done }()
	}
	wait.UntilWithContext(ctx, func(ctx context.Context) { _ = s.reconcile(ctx) }, interval)
}

func (s scheduler) logRetry(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil {
		s.logger.Warn("Планировщик повторит операцию при следующем опросе", "event", "scheduler.retry", "error", logging.Cause(err))
	}
}

func (s scheduler) deliveryLogger(d delivery) *slog.Logger {
	logger := s.logger.With("project_id", d.ProjectID, "delivery_id", d.ID, "attempt", d.Attempts, "attempt_id", d.AttemptID)
	if d.BuildID != "" {
		logger = logger.With("build_id", d.BuildID)
	}
	return logger
}

func (s scheduler) reconcile(ctx context.Context) (err error) {
	ctx = logging.WithRequest(ctx, "")
	s.logger = s.logger.With("request_id", logging.RequestID(ctx))
	defer func() { s.logRetry(ctx, err) }()
	items, err := s.engine.deliveries(ctx)
	if err != nil {
		return fmt.Errorf("не удалось получить список доставок: %w", err)
	}
	// Пока не выяснили исход прошлой публикации, нельзя перезаписывать её манифесты.
	for _, d := range items {
		if d.Status == "publishing" {
			s.logger = s.deliveryLogger(d)
			return s.recover(logging.WithProjectLogger(ctx, s.logger), d)
		}
	}
	if len(items) == 0 {
		return nil
	}
	d := items[0]
	if d.Attempts == math.MaxInt64 {
		return errors.New("исчерпан счётчик попыток доставки")
	}
	id, err := newAttemptID()
	if err != nil {
		return err
	}
	started, err := s.engine.patch(ctx, d, deliveryPatch{Status: "publishing", Attempt: d.Attempts + 1, AttemptID: id})
	if err != nil {
		// Ответ мог потеряться уже после фиксации попытки в PostgreSQL.
		d.Attempts++
		d.AttemptID = id
		s.logger = s.deliveryLogger(d)
		return fmt.Errorf("не удалось начать доставку %s: %w", d.ID, err)
	}
	s.logger = s.deliveryLogger(started)
	if started.Status != "publishing" {
		s.logger.Info("Доставка пропущена", "event", "delivery.skipped", "status", started.Status)
		return nil
	}
	s.logger.Info("Доставка начата", "event", "delivery.started", "config_revision", started.ConfigRevision)
	return s.prepareAndPublish(logging.WithProjectLogger(ctx, s.logger), started, nil)
}

func (s scheduler) recover(ctx context.Context, d delivery) error {
	manifests, err := s.loadAttempt(d)
	if err != nil {
		return fmt.Errorf("не удалось прочитать сохранённые манифесты доставки %s: %w", d.ID, err)
	}
	hadSaved := manifests != nil
	s.logger.Info("Восстановление доставки", "event", "delivery.recovering", "saved_manifests", hadSaved)
	if !hadSaved {
		var pg *postgresSettings
		if d.Config.PostgreSQL.Enabled {
			auth, err := s.django.authorize(ctx, d)
			if err != nil || auth.PostgreSQL == nil {
				return s.finish(ctx, d, "pending", "не удалось получить настройки PostgreSQL из Django", false)
			}
			pg = auth.PostgreSQL
		}
		manifests, err = s.render(ctx, d, pg)
		if err != nil {
			return s.finish(ctx, d, "pending", "не удалось восстановить манифесты выпуска", false)
		}
	}
	matches, err := s.matchesRemote(ctx, d, manifests)
	if err != nil {
		return fmt.Errorf("не удалось проверить публикацию доставки %s в удалённом репозитории: %w", d.ID, err)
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
		return s.finish(ctx, d, "pending", "проект отключён", hadSaved && !s.exclusiveProjectPaths)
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
		return s.finish(ctx, d, "pending", "не удалось проверить разрешение на развёртывание в Django", requireCurrent)
	}
	if !*auth.Allowed {
		return s.finish(ctx, d, "pending", "Django не разрешил развёртывание", requireCurrent)
	}
	if d.Config.PostgreSQL.Enabled && auth.PostgreSQL == nil {
		return s.finish(ctx, d, "pending", "не удалось получить настройки PostgreSQL из Django", requireCurrent)
	}
	manifests := saved
	if manifests == nil {
		manifests, err = s.render(ctx, d, auth.PostgreSQL)
		if err != nil {
			s.logger.Warn("Не удалось подготовить манифесты", "event", "delivery.render_failed", "error", logging.Cause(err))
			return s.finish(ctx, d, "pending", "не удалось подготовить манифесты выпуска", false)
		}
		if err := s.saveAttempt(d, manifests); err != nil {
			s.logger.Warn("Не удалось сохранить манифесты", "event", "delivery.save_failed", "error", logging.Cause(err))
			return s.finish(ctx, d, "pending", "не удалось сохранить манифесты выпуска", false)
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
			return fmt.Errorf("не удалось проверить публикацию устаревшей доставки %s: %w", d.ID, err)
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
		return s.finish(ctx, d, "pending", "проект отключён", requireCurrent)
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

	s.logger.Warn("Публикация не подтверждена, проверяем манифесты", "event", "delivery.unconfirmed", "error", logging.Cause(err))
	matches, err := s.matchesRemote(ctx, d, manifests)
	if err != nil {
		return fmt.Errorf("не удалось выяснить результат публикации доставки %s: %w", d.ID, err)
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
	return s.finish(ctx, d, "pending", "не удалось опубликовать выпуск", !s.exclusiveProjectPaths)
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
		return fmt.Errorf("не удалось сохранить доставку %s для ручной проверки: %w", d.ID, err)
	}
	s.logger.Warn("Исход публикации нужно проверить вручную", "event", "delivery.review", "record", name)
	return s.finish(ctx, d, "review", "", false)
}

func (s scheduler) refresh(ctx context.Context, d delivery) (delivery, error) {
	result, err := s.engine.patch(ctx, d, deliveryPatch{Status: "publishing", Attempt: d.Attempts, AttemptID: d.AttemptID})
	if err != nil {
		return delivery{}, fmt.Errorf("не удалось повторно проверить доставку %s: %w", d.ID, err)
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
		return fmt.Errorf("не удалось записать для доставки %s статус %s: %w", d.ID, status, err)
	}
	if result.Status == "pending" {
		s.logger.Warn("Доставка отложена", "event", "delivery.deferred", "status", result.Status, "reason", message, "next_attempt_at", patch.NextAttemptAt)
	} else {
		s.logger.Info("Доставка завершена", "event", "delivery.finished", "status", result.Status)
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
