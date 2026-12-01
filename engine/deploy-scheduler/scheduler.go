package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"time"

	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

type gitOps interface {
	Write(context.Context, string, []generator.Manifest) error
	MatchesRemote(context.Context, string, []generator.Manifest) (bool, error)
}

type scheduler struct {
	engine, django            *apiClient
	writer                    gitOps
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
	for ctx.Err() == nil {
		if err := reconcile(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("scheduler will retry", "error", err)
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s scheduler) reconcile(ctx context.Context) error {
	items, err := s.engine.deliveries(ctx)
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}
	for _, d := range items {
		if d.Status == "publishing" {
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
	if started.Status != "publishing" {
		return nil
	}
	return s.prepareAndPublish(ctx, started, nil)
}

func (s scheduler) recover(ctx context.Context, d delivery) error {
	manifests, err := s.loadAttempt(d)
	if err != nil {
		return fmt.Errorf("read saved manifests for %s: %w", d.ID, err)
	}
	hadSaved := manifests != nil
	if !hadSaved {
		var pg *postgresSettings
		if d.Config.PostgreSQL.Enabled {
			auth, err := s.django.authorize(ctx, d)
			if err != nil || auth.PostgreSQL == nil {
				return s.beforeWriteError(ctx, d, "Django PostgreSQL configuration unavailable")
			}
			pg = auth.PostgreSQL
		}
		manifests, err = s.render(ctx, d, pg)
		if err != nil {
			return s.beforeWriteError(ctx, d, "could not reconstruct release manifests")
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
		return s.supersedeAfterMismatch(ctx, d)
	}
	if !d.ProjectEnabled {
		return s.finish(ctx, d, "pending", "project is disabled", hadSaved && !s.exclusiveProjectPaths)
	}
	if !hadSaved {
		// No write ran for this attempt. Use the fresh authorization/configuration.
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
			s.logger.Warn("could not prepare delivery", "delivery", d.ID, "error", err)
			return s.finish(ctx, d, "pending", "release manifests could not be prepared", false)
		}
		if err := s.saveAttempt(d, manifests); err != nil {
			s.logger.Warn("could not persist delivery", "delivery", d.ID, "error", err)
			return s.finish(ctx, d, "pending", "release manifests could not be saved", false)
		}
	}
	// The Engine replays the same attempt and returns its current HEAD and activity.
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
			// This code has yet to call Write for the newly prepared attempt.
			return s.finish(ctx, d, "superseded", "", false)
		}
		return s.supersedeAfterMismatch(ctx, d)
	}
	if !d.ProjectEnabled {
		return s.finish(ctx, d, "pending", "project is disabled", requireCurrent)
	}

	writeCtx, cancel := context.WithTimeout(ctx, s.gitTimeout)
	err = s.writer.Write(writeCtx, d.ProjectID, manifests)
	cancel()
	if err == nil {
		return s.finish(ctx, d, "published", "", false)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	s.logger.Warn("GitOps write did not confirm success", "delivery", d.ID, "error", err)
	matches, err := s.matchesRemote(ctx, d, manifests)
	if err != nil {
		return fmt.Errorf("check ambiguous GitOps write for %s: %w", d.ID, err)
	}
	if matches {
		return s.finish(ctx, d, "published", "", false)
	}
	d, err = s.refresh(ctx, d)
	if err != nil || d.Status != "publishing" {
		return err
	}
	if !d.IsCurrent {
		return s.supersedeAfterMismatch(ctx, d)
	}
	return s.finish(ctx, d, "pending", "GitOps write failed", !s.exclusiveProjectPaths)
}

func (s scheduler) beforeWriteError(ctx context.Context, d delivery, message string) error {
	// A missing record means this attempt could not have called Write.
	// Engine can defer it, or supersede it if the revision is already stale.
	return s.finish(ctx, d, "pending", message, false)
}

func (s scheduler) supersedeAfterMismatch(ctx context.Context, d delivery) error {
	if !s.exclusiveProjectPaths {
		return fmt.Errorf("delivery %s is stale and prior publication cannot be ruled out", d.ID)
	}
	return s.finish(ctx, d, "superseded", "", false)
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
	s.logger.Info("delivery updated", "delivery", d.ID, "status", result.Status, "attempt", d.Attempts)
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

type savedAttempt struct {
	DeliveryID string               `json:"delivery_id"`
	Attempt    int64                `json:"attempt"`
	AttemptID  string               `json:"attempt_id"`
	Manifests  []generator.Manifest `json:"manifests"`
}

const attemptFile = "attempt.json"

func (s scheduler) loadAttempt(d delivery) ([]generator.Manifest, error) {
	f, err := os.Open(filepath.Join(s.stateDir, attemptFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var saved savedAttempt
	decoder := json.NewDecoder(io.LimitReader(f, 32<<20))
	if decoder.Decode(&saved) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("invalid saved manifest record")
	}
	if saved.DeliveryID != d.ID || saved.Attempt != d.Attempts || saved.AttemptID != d.AttemptID {
		return nil, nil
	}
	if len(saved.Manifests) == 0 {
		return nil, errors.New("saved manifest record is empty")
	}
	return saved.Manifests, nil
}

func (s scheduler) saveAttempt(d delivery, manifests []generator.Manifest) error {
	return saveState(s.stateDir, attemptFile, savedAttempt{d.ID, d.Attempts, d.AttemptID, manifests})
}

func saveState(dir, name string, value any) error {
	f, err := os.CreateTemp(dir, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := json.NewEncoder(f).Encode(value); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
