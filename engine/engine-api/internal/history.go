package engineapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
)

// Получаем ревизию и ID последней сборки одним запросом, чтобы они не разошлись.
// Снимок конфигурации не выдаём, в нём могут быть секреты приложения.
func (a api) history(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	var out json.RawMessage
	err := a.db.QueryRowContext(ctx, `
        SELECT json_build_object(
            'id', p.id, 'observed_revision', p.observed_revision, 'config_revision', p.config_revision,
            'sha', p.observed_sha, 'enabled', p.enabled, 'last_build_id', latest.id,
            'builds', COALESCE((
                SELECT json_agg(h ORDER BY h.observed_revision DESC, h.sequence DESC)
                FROM (
                    SELECT b.id, b.status, b.sequence, b.attempt, b.config_revision, e.sha,
                           e.observed_revision, b.created_at, b.ready_at, b.failed_service, b.failure_kind,
                           CASE WHEN b.updated_at >= now() - interval '7 days'
                                THEN b.diagnostics ELSE '{}'::jsonb END AS diagnostics
                    FROM builds b JOIN source_events e ON b.source_event_id = e.id
                    WHERE b.project_id = p.id
                    ORDER BY e.observed_revision DESC, b.sequence DESC LIMIT 12
                ) h
            ), '[]'::json))
        FROM projects p
        LEFT JOIN LATERAL (
            SELECT b.id FROM source_events e JOIN builds b ON b.source_event_id = e.id
            WHERE e.project_id = p.id AND e.observed_revision = p.observed_revision AND e.sha = p.observed_sha
            ORDER BY b.sequence DESC LIMIT 1
        ) latest ON true
        WHERE p.id = $1 AND p.lifecycle = 'active'`, id).Scan(&out)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	w.Header().Set("Cache-Control", "no-store")
	writeResult(w, http.StatusOK, out, err)
}

type rebuildRequest struct {
	Observed int64   `json:"observed_revision"`
	Config   int64   `json:"config_revision"`
	Last     *string `json:"last_build_id"`
}

func (a api) rebuild(w http.ResponseWriter, r *http.Request, id string) {
	var input rebuildRequest
	if !readJSON(w, r, &input) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	build, err := enqueue(ctx, a.db, id, input)
	if err == nil {
		record(w, "build_id", build, "attempt", 1)
	}
	writeResult(w, http.StatusAccepted, map[string]string{"id": build}, err)
}

func enqueue(ctx context.Context, db *sql.DB, id string, input rebuildRequest) (string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var event string
	err = tx.QueryRowContext(ctx, `
        SELECT e.id FROM projects p JOIN source_events e ON p.id = e.project_id
          AND p.observed_revision = e.observed_revision AND p.observed_sha = e.sha
        WHERE p.id = $1 AND p.enabled AND p.lifecycle = 'active' AND p.config IS NOT NULL
          AND p.observed_revision = $2 AND p.config_revision = $3 FOR UPDATE OF p`, id, input.Observed, input.Config).Scan(&event)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errConflict
	}
	if err != nil {
		return "", err
	}
	// Повторные сборки берут ту же блокировку, что и регистрация изменений, выдача сборки и публикация.
	var last *string
	var seq int
	var status string
	err = tx.QueryRowContext(ctx, `
        SELECT id, sequence, status FROM builds WHERE source_event_id = $1
        ORDER BY sequence DESC LIMIT 1`, event).Scan(&last, &seq, &status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if !sameString(input.Last, last) || status == "pending" || status == "running" {
		return "", errConflict
	}
	var build string
	err = tx.QueryRowContext(ctx, `
        INSERT INTO builds (id, source_event_id, project_id, status, config_snapshot, config_revision, sequence)
        SELECT gen_random_uuid(), $2, p.id, 'pending', p.config, p.config_revision, $3 FROM projects p
        WHERE p.id = $1 AND NOT EXISTS (
            SELECT 1 FROM deliveries d JOIN builds b ON b.id = d.build_id
            WHERE b.project_id = p.id AND d.status IN ('publishing', 'review')
        )
        RETURNING id`, id, event, seq+1).Scan(&build)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errConflict
	}
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `
        UPDATE deliveries d SET status = 'superseded', updated_at = now()
        FROM builds b WHERE d.build_id = b.id AND b.source_event_id = $1 AND d.status = 'pending'`, event)
	if err != nil {
		return "", err
	}
	return build, tx.Commit()
}
