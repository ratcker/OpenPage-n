package engineapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"
)

var (
	deletionSteps       = [...]string{"gitops", "argocd", "namespace", "ghcr"}
	errDeletionConflict = errors.New("project deletion is not ready or cleanup step is out of order")
)

type projectDeletion struct {
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	Ready          bool       `json:"ready"`
	CompletedSteps []string   `json:"completed_steps"`
	RequestedAt    *time.Time `json:"requested_at"`
	UpdatedAt      *time.Time `json:"updated_at"`
	CompletedAt    *time.Time `json:"completed_at"`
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
	    WHERE b.project_id = p.id AND d.status = 'publishing'
	)`

const projectDeletionByID = `SELECT ` + deletionColumns + `, (` + cleanupReady + `)
	FROM projects p WHERE p.id = $1`

func (a api) deleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	deletion, err := requestProjectDeletion(ctx, a.db, id)
	status := http.StatusAccepted
	if deletion.Status == "deleted" {
		status = http.StatusOK
	}
	writeResult(w, status, deletion, err)
}

func (a api) projectDeletion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	deletion, err := scanProjectDeletion(a.db.QueryRowContext(ctx, projectDeletionByID, id))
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

func (a api) patchDeletion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var input struct {
		Step string `json:"step"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	step := slices.Index(deletionSteps[:], input.Step) + 1
	if step == 0 {
		writeError(w, http.StatusBadRequest, "step must be gitops, argocd, namespace, or ghcr")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	deletion, err := recordCleanupStep(ctx, a.db, id, step)
	writeResult(w, http.StatusOK, deletion, err)
}

func scanProjectDeletion(row interface{ Scan(...any) error }) (projectDeletion, error) {
	var d projectDeletion
	var step int
	err := row.Scan(&d.ID, &d.Status, &step, &d.RequestedAt, &d.UpdatedAt, &d.CompletedAt, &d.Ready)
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
	rows, err := db.QueryContext(ctx, `SELECT `+deletionColumns+`, true FROM projects p
		WHERE `+cleanupReady+` ORDER BY p.deletion_requested_at, p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	deletions := []projectDeletion{}
	for rows.Next() {
		d, err := scanProjectDeletion(rows)
		if err != nil {
			return nil, err
		}
		deletions = append(deletions, d)
	}
	return deletions, rows.Err()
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
	d, err := scanProjectDeletion(tx.QueryRowContext(ctx, projectDeletionByID, id))
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}

func recordCleanupStep(ctx context.Context, db *sql.DB, id string, step int) (projectDeletion, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return projectDeletion{}, err
	}
	defer tx.Rollback()
	if _, err := lockProjectLifecycle(ctx, tx, id); err != nil {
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
	d, err = scanProjectDeletion(tx.QueryRowContext(ctx, projectDeletionByID, id))
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}
