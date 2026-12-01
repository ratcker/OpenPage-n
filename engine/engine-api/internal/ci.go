package engineapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/lib/pq"
)

var (
	errBuildNotFound = errors.New("build not found")
	errBuildConflict = errors.New("build state, PipelineRun, digest, or cleanup conflicts")
	errBuildService  = errors.New("service must be present in config_snapshot")
	errImageDigests  = errors.New("image_digests must contain valid immutable image references for services in the snapshot")
	imageRefPattern  = regexp.MustCompile(`^((([a-zA-Z0-9-]+\.)+[a-zA-Z0-9-]+|localhost)(:[0-9]+)?|[a-zA-Z0-9-]+:[0-9]+|\[[0-9a-fA-F:]+\](:[0-9]+)?)(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)+(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})?@(sha256:[0-9a-f]{64}|sha384:[0-9a-f]{96}|sha512:[0-9a-f]{128})$`)
)

type claimedBuild struct {
	ID                 string            `json:"id"`
	SourceEventID      string            `json:"source_event_id"`
	ProjectID          string            `json:"project_id"`
	RepoURL            string            `json:"repo_url"`
	SHA                string            `json:"sha"`
	Status             string            `json:"status"`
	ConfigRevision     int64             `json:"config_revision"`
	ConfigSnapshot     json.RawMessage   `json:"config_snapshot"`
	PipelineRuns       map[string]string `json:"pipeline_runs"`
	ImageDigests       map[string]string `json:"image_digests"`
	PipelineRunCleanup map[string]bool   `json:"pipeline_run_cleanup"`
	FailedService      *string           `json:"failed_service"`
}

type buildState struct {
	ID                 string            `json:"id"`
	Status             string            `json:"status"`
	PipelineRuns       map[string]string `json:"pipeline_runs"`
	ImageDigests       map[string]string `json:"image_digests"`
	PipelineRunCleanup map[string]bool   `json:"pipeline_run_cleanup"`
	FailedService      *string           `json:"failed_service"`
}

type buildPatch struct {
	PipelineRuns       map[string]string `json:"pipeline_runs"`
	Status             *string           `json:"status"`
	ImageDigests       map[string]string `json:"image_digests"`
	PipelineRunCleanup map[string]bool   `json:"pipeline_run_cleanup"`
	FailedService      *string           `json:"failed_service"`
}

func (a api) claim(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	build, err := claimBuild(ctx, a.db)
	if errors.Is(err, sql.ErrNoRows) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeResult(w, http.StatusOK, build, err)
}

func (a api) runningBuild(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	build, err := findRunningBuild(ctx, a.db)
	if errors.Is(err, sql.ErrNoRows) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeResult(w, http.StatusOK, build, err)
}

func (a api) patchBuild(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var input buildPatch
	if !readJSON(w, r, &input) {
		return
	}
	if len(input.PipelineRuns) == 0 && len(input.ImageDigests) == 0 &&
		len(input.PipelineRunCleanup) == 0 && input.Status == nil && input.FailedService == nil {
		writeError(w, http.StatusBadRequest, "pipeline_runs, image_digests, pipeline_run_cleanup, failed_service, or status is required")
		return
	}
	for _, name := range input.PipelineRuns {
		if len(name) > 253 || !lowerDNSName.MatchString(name) {
			writeError(w, http.StatusBadRequest, "PipelineRun names must be Kubernetes DNS names")
			return
		}
	}
	if input.Status != nil && *input.Status != "succeeded" && *input.Status != "failed" {
		writeError(w, http.StatusBadRequest, "status must be succeeded or failed")
		return
	}
	for _, image := range input.ImageDigests {
		if !imageRefPattern.MatchString(image) {
			writeError(w, http.StatusBadRequest, errImageDigests.Error())
			return
		}
	}
	for _, cleaned := range input.PipelineRunCleanup {
		if !cleaned {
			writeError(w, http.StatusBadRequest, "pipeline_run_cleanup only accepts true confirmations")
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	build, err := updateBuild(ctx, a.db, id, input)
	writeResult(w, http.StatusOK, build, err)
}

func claimBuild(ctx context.Context, db *sql.DB) (claimedBuild, error) {
	// Блокируем проект раньше сборки, как при наблюдении HEAD.
	build, err := scanClaimedBuild(db.QueryRowContext(ctx, `
		WITH candidate AS (
		    SELECT b.id, p.repo_url, e.sha
		    FROM builds b JOIN projects p ON p.id = b.project_id
		    JOIN source_events e ON e.id = b.source_event_id AND e.project_id = p.id
		    WHERE b.status = 'pending' AND p.enabled AND p.lifecycle = 'active'
		          AND e.observed_revision = p.observed_revision AND e.sha = p.observed_sha
		          AND NOT EXISTS (SELECT 1 FROM builds WHERE status = 'running')
		    ORDER BY b.created_at, b.id
		    LIMIT 1 FOR UPDATE OF p SKIP LOCKED
		)
		UPDATE builds b SET status = 'running', updated_at = now()
		FROM candidate c WHERE b.id = c.id AND b.status = 'pending'
		RETURNING b.id, b.source_event_id, b.project_id, c.repo_url, c.sha,
		          b.status, b.config_revision, b.config_snapshot,
		          b.pipeline_runs, b.image_digests, b.pipeline_run_cleanup, b.failed_service`))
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
		       b.pipeline_runs, b.image_digests, b.pipeline_run_cleanup, b.failed_service
		FROM builds b
		JOIN projects p ON p.id = b.project_id
		JOIN source_events e ON e.id = b.source_event_id AND e.project_id = b.project_id
		WHERE b.status = 'running'`))
}

func scanClaimedBuild(row *sql.Row) (claimedBuild, error) {
	var build claimedBuild
	var runs, digests, cleanup []byte
	err := row.Scan(
		&build.ID, &build.SourceEventID, &build.ProjectID, &build.RepoURL, &build.SHA,
		&build.Status, &build.ConfigRevision, &build.ConfigSnapshot,
		&runs, &digests, &cleanup, &build.FailedService)
	if err != nil {
		return build, err
	}
	if err := json.Unmarshal(runs, &build.PipelineRuns); err != nil {
		return build, err
	}
	if err := json.Unmarshal(digests, &build.ImageDigests); err != nil {
		return build, err
	}
	if err := json.Unmarshal(cleanup, &build.PipelineRunCleanup); err != nil {
		return build, err
	}
	return build, nil
}

func updateBuild(ctx context.Context, db *sql.DB, id string, input buildPatch) (buildState, error) {
	var build buildState
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return build, err
	}
	defer tx.Rollback()

	if input.Status != nil && *input.Status == "succeeded" {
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

	var snapshot, runs, digests, cleanup []byte
	err = tx.QueryRowContext(ctx, `
		SELECT id, status, pipeline_runs, image_digests, pipeline_run_cleanup, config_snapshot, failed_service
		FROM builds WHERE id = $1 FOR UPDATE`, id).Scan(
		&build.ID, &build.Status, &runs, &digests, &cleanup, &snapshot, &build.FailedService)
	if errors.Is(err, sql.ErrNoRows) {
		return build, errBuildNotFound
	}
	if err != nil {
		return build, err
	}
	if err := json.Unmarshal(runs, &build.PipelineRuns); err != nil {
		return build, err
	}
	if err := json.Unmarshal(digests, &build.ImageDigests); err != nil {
		return build, err
	}
	if err := json.Unmarshal(cleanup, &build.PipelineRunCleanup); err != nil {
		return build, err
	}
	var config projectConfig
	if err := json.Unmarshal(snapshot, &config); err != nil {
		return build, err
	}
	for name := range input.PipelineRuns {
		if _, ok := config.Services[name]; !ok {
			return build, errBuildService
		}
	}
	for name := range input.ImageDigests {
		if _, ok := config.Services[name]; !ok {
			return build, errBuildService
		}
	}
	for name := range input.PipelineRunCleanup {
		if _, ok := config.Services[name]; !ok {
			return build, errBuildService
		}
	}
	if input.FailedService != nil {
		if _, ok := config.Services[*input.FailedService]; !ok {
			return build, errBuildService
		}
	}

	changed := false
	for service, name := range input.PipelineRuns {
		if old, exists := build.PipelineRuns[service]; exists {
			if old != name {
				return build, errBuildConflict
			}
		} else {
			if build.Status != "running" || build.FailedService != nil {
				return build, errBuildConflict
			}
			for otherService, otherName := range build.PipelineRuns {
				if otherService != service && otherName == name {
					return build, errBuildConflict
				}
			}
			build.PipelineRuns[service] = name
			build.PipelineRunCleanup[service] = false
			changed = true
		}
	}
	for service, digest := range input.ImageDigests {
		if old, exists := build.ImageDigests[service]; exists {
			if old != digest {
				return build, errBuildConflict
			}
		} else {
			if build.Status != "running" {
				return build, errBuildConflict
			}
			build.ImageDigests[service] = digest
			changed = true
		}
	}
	for service := range input.PipelineRunCleanup {
		if _, exists := build.PipelineRuns[service]; !exists {
			return build, errBuildConflict
		}
		if !build.PipelineRunCleanup[service] {
			if build.Status != "running" {
				return build, errBuildConflict
			}
			build.PipelineRunCleanup[service] = true
			changed = true
		}
	}
	if input.FailedService != nil {
		service := *input.FailedService
		if build.PipelineRuns[service] == "" {
			return build, errBuildConflict
		}
		if build.FailedService == nil {
			if build.Status != "running" {
				return build, errBuildConflict
			}
			build.FailedService = input.FailedService
			changed = true
		} else if *build.FailedService != service {
			return build, errBuildConflict
		}
	}
	if build.FailedService != nil && build.ImageDigests[*build.FailedService] != "" {
		return build, errBuildConflict
	}

	if build.Status != "running" {
		if input.Status != nil && *input.Status != build.Status {
			return build, errBuildConflict
		}
		return build, tx.Commit()
	}
	if input.Status != nil {
		for service := range build.PipelineRuns {
			if !build.PipelineRunCleanup[service] {
				return build, errBuildConflict
			}
		}
		if *input.Status == "succeeded" {
			if build.FailedService != nil {
				return build, errBuildConflict
			}
			for service := range config.Services {
				if build.ImageDigests[service] == "" || build.PipelineRuns[service] == "" {
					return build, errBuildConflict
				}
			}
		}
		build.Status = *input.Status
		changed = true
	}
	if !changed {
		return build, tx.Commit()
	}

	runJSON, err := json.Marshal(build.PipelineRuns)
	if err != nil {
		return build, err
	}
	digestJSON, err := json.Marshal(build.ImageDigests)
	if err != nil {
		return build, err
	}
	cleanupJSON, err := json.Marshal(build.PipelineRunCleanup)
	if err != nil {
		return build, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE builds
		SET status = $2, pipeline_runs = $3::jsonb, image_digests = $4::jsonb,
		    pipeline_run_cleanup = $5::jsonb, failed_service = $6, updated_at = now()
		WHERE id = $1`, id, build.Status, string(runJSON), string(digestJSON), string(cleanupJSON), build.FailedService); err != nil {
		return build, err
	}
	if build.Status == "succeeded" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO deliveries (id, build_id, status)
			SELECT gen_random_uuid(), b.id,
			       CASE WHEN e.observed_revision = p.observed_revision THEN 'pending' ELSE 'superseded' END
			FROM builds b JOIN projects p ON p.id = b.project_id
			JOIN source_events e ON e.id = b.source_event_id
			WHERE b.id = $1 AND p.lifecycle = 'active'`, id); err != nil {
			return build, err
		}
	}
	return build, tx.Commit()
}
