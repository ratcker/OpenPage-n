package engineapi

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"

	"github.com/lib/pq"
	"github.com/ratcker/OpenPage-n/engine/internal/buildlog"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

var (
	errBuildNotFound = errors.New("сборка не найдена")
	errBuildConflict = errors.New("конфликт состояния сборки, PipelineRun, дайджеста образа или данных об очистке")
	errBuildService  = errors.New("сервис должен присутствовать в config_snapshot")
	errImageDigests  = errors.New("для сервисов из снимка конфигурации укажите в image_digests ссылки на образы с фиксированными дайджестами")
)

type claimedBuild struct {
	Attempt int `json:"attempt"`
	buildState
	SourceEventID  string          `json:"source_event_id"`
	ProjectID      string          `json:"project_id"`
	RepoURL        string          `json:"repo_url"`
	SHA            string          `json:"sha"`
	ConfigRevision int64           `json:"config_revision"`
	ConfigSnapshot json.RawMessage `json:"config_snapshot"`
}

// PostgreSQL хранит состояние каждого сервиса в JSONB.
type serviceMap[T any] map[string]T

func (m *serviceMap[T]) Scan(value any) error {
	data, ok := value.([]byte)
	if !ok {
		return errors.New("ожидался объект JSONB с данными сервисов")
	}
	return json.Unmarshal(data, m)
}

func (m serviceMap[T]) Value() (driver.Value, error) {
	data, err := json.Marshal(m)
	return string(data), err
}

type buildState struct {
	projectID          string
	attempt            int
	deliveryID         string
	Diagnostics        serviceMap[buildlog.Log] `json:"diagnostics,omitempty"`
	ID                 string                   `json:"id"`
	Status             string                   `json:"status"`
	PipelineRuns       serviceMap[string]       `json:"pipeline_runs"`
	ImageDigests       serviceMap[string]       `json:"image_digests"`
	PipelineRunCleanup serviceMap[bool]         `json:"pipeline_run_cleanup"`
	FailedService      *string                  `json:"failed_service"`
}

type buildPatch struct {
	Diagnostics        serviceMap[buildlog.Log] `json:"diagnostics,omitempty"`
	PipelineRuns       serviceMap[string]       `json:"pipeline_runs"`
	Status             *string                  `json:"status"`
	ImageDigests       serviceMap[string]       `json:"image_digests"`
	PipelineRunCleanup serviceMap[bool]         `json:"pipeline_run_cleanup"`
	FailedService      *string                  `json:"failed_service"`
}

func (a api) buildHandler(query func(context.Context, *sql.DB) (claimedBuild, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
		defer cancel()
		build, err := query(ctx, a.db)
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err == nil {
			record(w, "project_id", build.ProjectID, "build_id", build.ID, "attempt", build.Attempt)
		}
		writeResult(w, http.StatusOK, build, err)
	}
}

func (a api) patchBuild(w http.ResponseWriter, r *http.Request, id string) {
	var input buildPatch
	if !readJSON(w, r, &input) {
		return
	}
	if len(input.PipelineRuns) == 0 && len(input.ImageDigests) == 0 &&
		len(input.PipelineRunCleanup) == 0 && input.Status == nil && input.FailedService == nil {
		writeError(w, http.StatusBadRequest, "укажите хотя бы одно поле из списка pipeline_runs, image_digests, pipeline_run_cleanup, failed_service, status")
		return
	}
	for service, log := range input.Diagnostics {
		raw, _ := json.Marshal(log)
		if !log.Valid() || len(raw) > 4096 || (input.ImageDigests[service] == "" && (input.FailedService == nil || *input.FailedService != service)) {
			writeError(w, http.StatusBadRequest, "некорректные данные диагностики сборки")
			return
		}
	}
	for _, name := range input.PipelineRuns {
		if !validate.DNSName(name) {
			writeError(w, http.StatusBadRequest, "имена PipelineRun должны соответствовать правилам Kubernetes для DNS-имён")
			return
		}
	}
	if input.Status != nil && *input.Status != "succeeded" && *input.Status != "failed" {
		writeError(w, http.StatusBadRequest, "допустимые значения status — succeeded и failed")
		return
	}
	for _, image := range input.ImageDigests {
		if !validate.ImageReference(image) {
			writeError(w, http.StatusBadRequest, errImageDigests.Error())
			return
		}
	}
	for _, cleaned := range input.PipelineRunCleanup {
		if !cleaned {
			writeError(w, http.StatusBadRequest, "в pipeline_run_cleanup для подтверждения очистки допустимо только значение true")
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	build, err := updateBuild(ctx, a.db, id, input)
	if build.projectID != "" {
		record(w, "project_id", build.projectID, "attempt", build.attempt)
	}
	if err == nil {
		record(w, "build_status", build.Status)
		if build.FailedService != nil {
			record(w, "failed_service", *build.FailedService)
		}
		if build.deliveryID != "" {
			record(w, "delivery_id", build.deliveryID)
		}
	}
	writeResult(w, http.StatusOK, build, err)
}

func claimBuild(ctx context.Context, db *sql.DB) (claimedBuild, error) {
	// При опросе очереди удаляем старые логи небольшими порциями. Историю сборок сохраняем.
	if _, err := db.ExecContext(ctx, `
        UPDATE builds SET diagnostics = '{}' WHERE id IN (
            SELECT id FROM builds
            WHERE diagnostics <> '{}' AND status IN ('failed', 'succeeded')
              AND updated_at < now() - interval '7 days'
            LIMIT 100 FOR UPDATE SKIP LOCKED
        )`); err != nil {
		return claimedBuild{}, err
	}
	// Блокируем проект раньше сборки, как при наблюдении HEAD.
	build, err := scanClaimedBuild(db.QueryRowContext(ctx, `
		WITH candidate AS (
		    SELECT b.id, p.repo_url, e.sha
		    FROM builds b JOIN projects p ON p.id = b.project_id
		    JOIN source_events e ON e.id = b.source_event_id AND e.project_id = p.id
		    WHERE b.status = 'pending' AND b.ready_at <= statement_timestamp()
		          AND (b.sequence = 1 OR b.config_revision = p.config_revision)
		          AND p.enabled AND p.lifecycle = 'active'
		          AND e.observed_revision = p.observed_revision AND e.sha = p.observed_sha
		          AND NOT EXISTS (SELECT 1 FROM builds WHERE status = 'running')
		    ORDER BY b.created_at, b.id
		    LIMIT 1 FOR UPDATE OF p SKIP LOCKED
		)
		UPDATE builds b SET status = 'running', updated_at = now()
		FROM candidate c WHERE b.id = c.id AND b.status = 'pending'
		RETURNING b.id, b.source_event_id, b.project_id, c.repo_url, c.sha,
		          b.status, b.config_revision, b.config_snapshot,
		          b.pipeline_runs, b.image_digests, b.pipeline_run_cleanup, b.failed_service, b.attempt, b.diagnostics`))
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == "builds_single_running" {
		// Другой запрос успел занять единственное место running.
		return build, sql.ErrNoRows
	}
	return build, err
}

func findRunningBuild(ctx context.Context, db *sql.DB) (claimedBuild, error) {
	return scanClaimedBuild(db.QueryRowContext(ctx, `
		SELECT b.id, b.source_event_id, b.project_id, p.repo_url, e.sha,
		       b.status, b.config_revision, b.config_snapshot,
		       b.pipeline_runs, b.image_digests, b.pipeline_run_cleanup, b.failed_service, b.attempt, b.diagnostics
		FROM builds b
		JOIN projects p ON p.id = b.project_id
		JOIN source_events e ON e.id = b.source_event_id AND e.project_id = b.project_id
		WHERE b.status = 'running'`))
}

func scanClaimedBuild(row *sql.Row) (claimedBuild, error) {
	var build claimedBuild
	err := row.Scan(
		&build.ID, &build.SourceEventID, &build.ProjectID, &build.RepoURL, &build.SHA,
		&build.Status, &build.ConfigRevision, &build.ConfigSnapshot,
		&build.PipelineRuns, &build.ImageDigests, &build.PipelineRunCleanup, &build.FailedService, &build.Attempt, &build.Diagnostics)
	return build, err
}

func updateBuild(ctx context.Context, db *sql.DB, id string, input buildPatch) (buildState, error) {
	var build buildState
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return build, err
	}
	defer tx.Rollback()

	if input.Status != nil {
		// Порядок блокировок совпадает с наблюдением HEAD: сначала проект.
		var projectID string
		err := tx.QueryRowContext(ctx, `
			SELECT p.id FROM projects p JOIN builds b ON b.project_id = p.id
			WHERE b.id = $1 FOR UPDATE OF p`, id).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return build, errBuildNotFound
		}
		if err != nil {
			return build, err
		}
	}

	var snapshot []byte
	err = tx.QueryRowContext(ctx, `
		SELECT project_id, attempt, id, status, pipeline_runs, image_digests, pipeline_run_cleanup, config_snapshot, failed_service, diagnostics
		FROM builds WHERE id = $1 FOR UPDATE`, id).Scan(
		&build.projectID, &build.attempt, &build.ID, &build.Status, &build.PipelineRuns, &build.ImageDigests, &build.PipelineRunCleanup, &snapshot, &build.FailedService, &build.Diagnostics)
	if errors.Is(err, sql.ErrNoRows) {
		return build, errBuildNotFound
	}
	if err != nil {
		return build, err
	}
	var config projectConfig
	if err := json.Unmarshal(snapshot, &config); err != nil {
		return build, err
	}
	changed, err := build.apply(input, config.Services)
	if err != nil {
		return build, err
	}
	if !changed {
		return build, tx.Commit()
	}

	var kind *string
	if build.FailedService != nil {
		failure := build.Diagnostics[*build.FailedService].Kind()
		kind = &failure
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE builds
		SET status = $2, pipeline_runs = $3::jsonb, image_digests = $4::jsonb,
		    pipeline_run_cleanup = $5::jsonb, failed_service = $6, diagnostics=$7::jsonb, failure_kind=$8, updated_at = now()
		WHERE id = $1`, id, build.Status, build.PipelineRuns, build.ImageDigests, build.PipelineRunCleanup, build.FailedService, build.Diagnostics, kind); err != nil {
		return build, err
	}
	if build.Status == "failed" {
		// Новый ID отделяет ресурсы, теги и состояние очистки от предыдущей попытки.
		_, err = tx.ExecContext(ctx, `
            INSERT INTO builds (id, source_event_id, project_id, status, config_revision,
                                config_snapshot, sequence, attempt, ready_at)
            SELECT gen_random_uuid(), b.source_event_id, b.project_id, 'pending', b.config_revision,
                   b.config_snapshot, b.sequence + 1, b.attempt + 1,
                   statement_timestamp() + CASE b.attempt
                       WHEN 1 THEN interval '30 seconds' ELSE interval '2 minutes' END
            FROM builds b
            JOIN projects p ON p.id = b.project_id
            JOIN source_events e ON e.id = b.source_event_id AND e.project_id = p.id
            WHERE b.id = $1 AND b.attempt < 3 AND b.failure_kind = 'transient'
              AND p.enabled AND p.lifecycle = 'active' AND b.config_revision = p.config_revision
              AND e.observed_revision = p.observed_revision AND e.sha = p.observed_sha`, id)
		if err != nil {
			return build, err
		}
	}
	if build.Status == "succeeded" {
		err := tx.QueryRowContext(ctx, `
			INSERT INTO deliveries (id, build_id, status)
			SELECT gen_random_uuid(), b.id,
			       CASE WHEN e.observed_revision = p.observed_revision THEN 'pending' ELSE 'superseded' END
			FROM builds b JOIN projects p ON p.id = b.project_id
			JOIN source_events e ON e.id = b.source_event_id
			WHERE b.id = $1 AND p.lifecycle = 'active' RETURNING id`, id).Scan(&build.deliveryID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return build, err
		}
	}
	return build, tx.Commit()
}

func (m serviceMap[T]) matches(services map[string]serviceConfig) bool {
	for name := range m {
		if _, ok := services[name]; !ok {
			return false
		}
	}
	return true
}

// Проверяем все имена до перехода состояния, чтобы отличить неверный запрос от конфликта.
func (b *buildState) apply(input buildPatch, services map[string]serviceConfig) (bool, error) {
	if !input.PipelineRuns.matches(services) || !input.ImageDigests.matches(services) ||
		!input.PipelineRunCleanup.matches(services) {
		return false, errBuildService
	}
	if input.FailedService != nil {
		if _, ok := services[*input.FailedService]; !ok {
			return false, errBuildService
		}
	}

	running := b.Status == "running"
	changed := false
	for service, log := range input.Diagnostics {
		if old, ok := b.Diagnostics[service]; ok {
			if !reflect.DeepEqual(old, log) {
				return false, errBuildConflict
			}
			continue
		}
		if !running || b.PipelineRuns[service] == "" || b.PipelineRunCleanup[service] {
			return false, errBuildConflict
		}
		b.Diagnostics[service] = log
		changed = true
	}
	for service, name := range input.PipelineRuns {
		if old, exists := b.PipelineRuns[service]; exists {
			if old != name {
				return false, errBuildConflict
			}
			continue
		}
		if !running || b.FailedService != nil {
			return false, errBuildConflict
		}
		for _, other := range b.PipelineRuns {
			if name == other {
				return false, errBuildConflict
			}
		}
		b.PipelineRuns[service] = name
		b.PipelineRunCleanup[service] = false
		changed = true
	}
	for service, digest := range input.ImageDigests {
		if previous, exists := b.ImageDigests[service]; exists {
			if previous != digest {
				return false, errBuildConflict
			}
			continue
		}
		if !running || b.PipelineRuns[service] == "" {
			return false, errBuildConflict
		}
		b.ImageDigests[service] = digest
		changed = true
	}
	for service := range input.PipelineRunCleanup {
		if _, exists := b.PipelineRuns[service]; !exists {
			return false, errBuildConflict
		}
		if b.PipelineRunCleanup[service] {
			continue
		}
		if !running {
			return false, errBuildConflict
		}
		b.PipelineRunCleanup[service] = true
		changed = true
	}
	if input.FailedService != nil {
		if b.PipelineRuns[*input.FailedService] == "" {
			return false, errBuildConflict
		}
		if b.FailedService == nil && running {
			b.FailedService = input.FailedService
			changed = true
		} else if !sameString(input.FailedService, b.FailedService) {
			return false, errBuildConflict
		}
	}
	if b.FailedService != nil && b.ImageDigests[*b.FailedService] != "" {
		return false, errBuildConflict
	}
	// После перезапуска адаптер читает только сохранённый результат.
	// Удалённый PipelineRun без результата оставил бы очередь в состоянии running.
	for service := range input.PipelineRunCleanup {
		if b.ImageDigests[service] == "" && b.FailedService == nil {
			return false, errBuildConflict
		}
	}
	if input.Status == nil || *input.Status == b.Status {
		return changed, nil
	}
	if !running || !b.canFinish(*input.Status, services) {
		return false, errBuildConflict
	}
	b.Status = *input.Status
	return true, nil
}

func (b buildState) canFinish(status string, services map[string]serviceConfig) bool {
	for service := range b.PipelineRuns {
		if !b.PipelineRunCleanup[service] {
			return false
		}
	}
	if status == "failed" {
		return true
	}
	if b.FailedService != nil {
		return false
	}
	for service := range services {
		if b.ImageDigests[service] == "" || b.PipelineRuns[service] == "" {
			return false
		}
	}
	return true
}
