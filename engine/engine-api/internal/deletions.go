package engineapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/lib/pq"
)

var (
	deletionSteps       = [...]string{"gitops", "argocd", "namespace", "ghcr"}
	errDeletionConflict = errors.New("проект ещё не готов к удалению или нарушен порядок шагов очистки")
	errPurgeConflict    = errors.New("очистка проекта, сборки или доставки ещё не завершены")
)

type projectDeletion struct {
	Services       *pq.StringArray `json:"services,omitempty"`
	ID             string          `json:"id"`
	Status         string          `json:"status"`
	Ready          bool            `json:"ready"`
	CompletedSteps []string        `json:"completed_steps"`
	RequestedAt    *time.Time      `json:"requested_at"`
	UpdatedAt      *time.Time      `json:"updated_at"`
	CompletedAt    *time.Time      `json:"completed_at"`
}

const deletionColumns = `
	p.id, p.lifecycle, p.cleanup_step, p.deletion_requested_at,
	CASE WHEN p.deletion_requested_at IS NOT NULL THEN p.updated_at END,
	p.deletion_completed_at`

const cleanupReady = `
	p.lifecycle = 'deleting'
	AND NOT EXISTS (
	    SELECT 1 FROM builds b WHERE b.project_id = p.id AND b.status = 'running'
	)
	AND NOT EXISTS (
	    SELECT 1 FROM deliveries d JOIN builds b ON b.id = d.build_id
	    WHERE b.project_id = p.id AND d.status IN ('publishing', 'review')
	)`

const projectDeletionByID = `SELECT ` + deletionColumns + `, NULL::text[], (` + cleanupReady + `)
	FROM projects p WHERE p.id = $1`

// Платформа может впервые запросить итог удаления уже после purge.
const purgedDeletionByID = `SELECT id, 'deleted', $2::smallint, NULL, NULL, NULL, NULL::text[], false
	FROM purged_project_ids WHERE id = $1`

func (a api) deleteProject(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	deletion, err := requestProjectDeletion(ctx, a.db, id)
	status := http.StatusAccepted
	if deletion.Status == "deleted" {
		status = http.StatusOK
	}
	writeResult(w, status, deletion, err)
}

func (a api) purgeProject(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	err := purgeProject(ctx, a.db, id)
	writeResult(w, http.StatusNoContent, nil, err)
}

func (a api) projectDeletion(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	const query = projectDeletionByID + " UNION ALL " + purgedDeletionByID
	deletion, err := scanProjectDeletion(a.db.QueryRowContext(ctx, query, id, len(deletionSteps)))
	w.Header().Set("Cache-Control", "no-store")
	writeResult(w, http.StatusOK, deletion, err)
}

func (a api) schedulerDeletions(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	deletions, err := listProjectDeletions(ctx, a.db)
	w.Header().Set("Cache-Control", "no-store")
	writeResult(w, http.StatusOK, deletions, err)
}

func (a api) patchDeletion(w http.ResponseWriter, r *http.Request, id string) {
	var input struct {
		Step string `json:"step"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	step := slices.Index(deletionSteps[:], input.Step) + 1
	if step == 0 {
		writeError(w, http.StatusBadRequest, "допустимые значения step — gitops, argocd, namespace и ghcr")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	deletion, err := recordCleanupStep(ctx, a.db, id, step)
	writeResult(w, http.StatusOK, deletion, err)
}

func scanProjectDeletion(row rowScanner) (projectDeletion, error) {
	var d projectDeletion
	var step int
	err := row.Scan(&d.ID, &d.Status, &step, &d.RequestedAt, &d.UpdatedAt, &d.CompletedAt, &d.Services, &d.Ready)
	if errors.Is(err, sql.ErrNoRows) {
		return d, errNotFound
	}
	if err != nil {
		return d, err
	}
	d.CompletedSteps = deletionSteps[:step]
	return d, nil
}

func listProjectDeletions(ctx context.Context, db *sql.DB) ([]projectDeletion, error) {
	// Только планировщику нужны имена пакетов, включая запуски без сохранённого дайджеста.
	const query = `SELECT ` + deletionColumns + `,
	ARRAY(
	    SELECT jsonb_object_keys(p.config->'services')
	    UNION
	    SELECT jsonb_object_keys(b.pipeline_runs) FROM builds b WHERE b.project_id = p.id
	    ORDER BY 1
	), true FROM projects p
		WHERE ` + cleanupReady + ` ORDER BY p.deletion_requested_at, p.id`
	return queryList(ctx, db, query, scanProjectDeletion)
}

func lockProjectLifecycle(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var status string
	err := tx.QueryRowContext(ctx, "SELECT lifecycle FROM projects WHERE id = $1 FOR UPDATE", id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return status, err
}

func requestProjectDeletion(ctx context.Context, db *sql.DB, id string) (projectDeletion, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return projectDeletion{}, err
	}
	defer tx.Rollback()

	// Выдача сборки и начало доставки тоже блокируют строку проекта.
	status, err := lockProjectLifecycle(ctx, tx, id)
	if errors.Is(err, errNotFound) {
		return purgedDeletion(ctx, tx, id)
	}
	if err != nil {
		return projectDeletion{}, err
	}
	if status == "active" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE projects SET lifecycle = 'deleting', enabled = false,
			    deletion_requested_at = statement_timestamp(), updated_at = statement_timestamp()
			WHERE id = $1`, id); err != nil {
			return projectDeletion{}, err
		}
		if err := supersedePending(ctx, tx, id); err != nil {
			return projectDeletion{}, err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE deliveries d SET status = 'superseded', updated_at = statement_timestamp()
			FROM builds b WHERE b.id = d.build_id AND b.project_id = $1 AND d.status = 'pending'`, id); err != nil {
			return projectDeletion{}, err
		}
	}
	return commitDeletion(ctx, tx, id)
}

func recordCleanupStep(ctx context.Context, db *sql.DB, id string, step int) (projectDeletion, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return projectDeletion{}, err
	}
	defer tx.Rollback()
	_, err = lockProjectLifecycle(ctx, tx, id)
	if errors.Is(err, errNotFound) {
		return purgedDeletion(ctx, tx, id)
	}
	if err != nil {
		return projectDeletion{}, err
	}
	d, err := scanProjectDeletion(tx.QueryRowContext(ctx, projectDeletionByID, id))
	if err != nil {
		return d, err
	}
	completed := len(d.CompletedSteps)
	if step <= completed {
		return d, tx.Commit()
	}
	if !d.Ready || step != completed+1 {
		return d, errDeletionConflict
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE projects SET cleanup_step = $2, updated_at = statement_timestamp(),
		    lifecycle = CASE WHEN $3 THEN 'deleted' ELSE 'deleting' END,
		    deletion_completed_at = CASE WHEN $3 THEN statement_timestamp() ELSE NULL END
		WHERE id = $1`, id, step, step == len(deletionSteps)); err != nil {
		return d, err
	}
	return commitDeletion(ctx, tx, id)
}

func commitDeletion(ctx context.Context, tx *sql.Tx, id string) (projectDeletion, error) {
	d, err := scanProjectDeletion(tx.QueryRowContext(ctx, projectDeletionByID, id))
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}

func purgedDeletion(ctx context.Context, tx *sql.Tx, id string) (projectDeletion, error) {
	return scanProjectDeletion(tx.QueryRowContext(ctx, purgedDeletionByID, id, len(deletionSteps)))
}

func purgeProject(ctx context.Context, db *sql.DB, id string) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	status, err := lockProjectLifecycle(ctx, tx, id)
	if errors.Is(err, errNotFound) {
		// В том числе если дождались завершения параллельного purge.
		_, err = purgedDeletion(ctx, tx, id)
		return err
	}
	if err != nil {
		return err
	}
	if status != "deleted" {
		return errPurgeConflict
	}

	err = tx.QueryRowContext(ctx, `
		INSERT INTO purged_project_ids (id)
		SELECT p.id FROM projects p
		WHERE p.id = $1 AND NOT p.enabled AND p.cleanup_step = $2
		  AND p.deletion_completed_at IS NOT NULL
		  AND NOT EXISTS (
		      SELECT 1 FROM builds b LEFT JOIN deliveries d ON d.build_id = b.id
		      WHERE b.project_id = p.id AND (
		          b.status NOT IN ('succeeded', 'failed', 'superseded')
		          OR d.status NOT IN ('published', 'superseded')
		          OR EXISTS (
		              SELECT 1 FROM jsonb_object_keys(b.pipeline_runs) AS run(service)
		              WHERE b.pipeline_run_cleanup -> run.service IS DISTINCT FROM 'true'::jsonb
		          )
		      )
		  )
		RETURNING id`, id, len(deletionSteps)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errPurgeConflict
	}
	if err != nil {
		return err
	}

	for _, query := range []string{
		"DELETE FROM deliveries d USING builds b WHERE d.build_id = b.id AND b.project_id = $1",
		"DELETE FROM builds WHERE project_id = $1",
		"DELETE FROM source_events WHERE project_id = $1",
		"DELETE FROM projects WHERE id = $1",
	} {
		if _, err := tx.ExecContext(ctx, query, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
