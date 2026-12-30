package engineapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

var (
	errDeliveryNotFound = errors.New("доставка не найдена")
	errDeliveryConflict = errors.New("конфликт состояния доставки или попытки публикации")
)

type delivery struct {
	ID               string          `json:"id"`
	BuildID          string          `json:"build_id"`
	ProjectID        string          `json:"project_id"`
	SHA              string          `json:"sha"`
	ObservedRevision int64           `json:"observed_revision"`
	ConfigRevision   int64           `json:"config_revision"`
	ConfigSnapshot   json.RawMessage `json:"config_snapshot"`
	ImageDigests     json.RawMessage `json:"image_digests"`
	Status           string          `json:"status"`
	Attempts         int64           `json:"attempts"`
	AttemptID        *string         `json:"attempt_id"`
	LastError        *string         `json:"last_error"`
	NextAttemptAt    time.Time       `json:"next_attempt_at"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	PublishedAt      *time.Time      `json:"published_at"`
	IsCurrent        bool            `json:"is_current"`
	ProjectEnabled   bool            `json:"project_enabled"`
	ready            bool
}

type deliveryPatch struct {
	Status         string     `json:"status"`
	Attempt        *int64     `json:"attempt"`
	AttemptID      *string    `json:"attempt_id"`
	LastError      *string    `json:"last_error"`
	NextAttemptAt  *time.Time `json:"next_attempt_at"`
	RequireCurrent bool       `json:"require_current"`
}

// Проверяем очередь и под блокировкой проекта: с момента чтения списка
// предыдущая попытка публикации могла перейти в review.
const deliveryReady = `
	d.next_attempt_at <= statement_timestamp() AND NOT EXISTS (
	    SELECT 1 FROM deliveries held JOIN builds hb ON hb.id = held.build_id
	    WHERE held.status = 'review' AND hb.project_id = p.id
	)`

const deliverySelect = `
	SELECT d.id, d.build_id, b.project_id, e.sha, e.observed_revision, b.config_revision,
	       b.config_snapshot, b.image_digests, d.status, d.attempts, d.attempt_id, d.last_error,
	       d.next_attempt_at, d.created_at, d.updated_at, d.published_at,
	       e.observed_revision = p.observed_revision AND p.lifecycle = 'active', p.enabled,
	       ` + deliveryReady + `
	FROM deliveries d JOIN builds b ON b.id = d.build_id
	JOIN projects p ON p.id = b.project_id JOIN source_events e ON e.id = b.source_event_id`

func (a api) schedulerDeliveries(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	status := r.URL.Query().Get("status")
	if status != "" && status != "review" {
		writeError(w, http.StatusBadRequest, "укажите status=review или опустите параметр status")
		return
	}
	deliveries, err := listDeliveries(ctx, a.db, status == "review")
	w.Header().Set("Cache-Control", "no-store")
	writeResult(w, http.StatusOK, deliveries, err)
}

func (a api) patchDelivery(w http.ResponseWriter, r *http.Request, id string) {
	var input deliveryPatch
	if !readJSON(w, r, &input) {
		return
	}
	if err := input.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	record(w, "attempt", *input.Attempt)
	if input.AttemptID != nil {
		record(w, "attempt_id", *input.AttemptID)
	}
	d, err := updateDelivery(ctx, a.db, id, input)
	if d.ProjectID != "" {
		record(w, "project_id", d.ProjectID, "build_id", d.BuildID)
	}
	if err == nil {
		record(w, "delivery_status", d.Status)
	}
	writeResult(w, http.StatusOK, d, err)
}

func (input *deliveryPatch) validate() error {
	switch input.Status {
	case "publishing", "published", "pending", "superseded", "review":
	default:
		return errors.New("допустимые значения status — publishing, published, pending, superseded и review")
	}
	if input.Attempt == nil || *input.Attempt < 0 || (*input.Attempt == 0 && input.Status != "superseded") {
		return errors.New("значение attempt должно быть положительным, кроме замены ещё не начатой доставки, когда допустим ноль")
	}
	if *input.Attempt == 0 {
		if input.AttemptID != nil {
			return errors.New("при attempt=0 пропустите поле attempt_id или укажите null")
		}
	} else {
		if input.AttemptID == nil || !validate.UUID(strings.ToLower(*input.AttemptID)) {
			return errors.New("укажите attempt_id в формате UUID")
		}
		*input.AttemptID = strings.ToLower(*input.AttemptID)
	}
	if input.Status == "pending" && input.NextAttemptAt == nil {
		return errors.New("для статуса pending укажите next_attempt_at")
	}
	if input.Status != "pending" && (input.LastError != nil || input.NextAttemptAt != nil || input.RequireCurrent) {
		return errors.New("параметры last_error, next_attempt_at и require_current=true допустимы только для статуса pending")
	}
	if input.LastError != nil && strings.ContainsRune(*input.LastError, 0) {
		return errors.New("поле last_error не должно содержать нулевой символ")
	}
	if input.NextAttemptAt != nil {
		*input.NextAttemptAt = input.NextAttemptAt.UTC().Truncate(time.Microsecond)
	}
	return nil
}

func listDeliveries(ctx context.Context, db *sql.DB, reviewOnly bool) ([]delivery, error) {
	query := deliverySelect + `
		WHERE d.status = 'publishing'
		   OR (d.status = 'pending' AND p.enabled AND p.lifecycle = 'active'
		       AND e.observed_revision = p.observed_revision
		       AND ` + deliveryReady + `)
		ORDER BY (d.status = 'publishing') DESC, d.next_attempt_at, d.created_at, d.id`
	if reviewOnly {
		query = deliverySelect + ` WHERE d.status = 'review' ORDER BY d.updated_at, d.id`
	}
	return queryList(ctx, db, query, scanDelivery)
}

func scanDelivery(row rowScanner) (delivery, error) {
	var d delivery
	err := row.Scan(&d.ID, &d.BuildID, &d.ProjectID, &d.SHA, &d.ObservedRevision, &d.ConfigRevision,
		&d.ConfigSnapshot, &d.ImageDigests, &d.Status, &d.Attempts, &d.AttemptID, &d.LastError,
		&d.NextAttemptAt, &d.CreatedAt, &d.UpdatedAt, &d.PublishedAt,
		&d.IsCurrent, &d.ProjectEnabled, &d.ready)
	return d, err
}

func updateDelivery(ctx context.Context, db *sql.DB, id string, input deliveryPatch) (delivery, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return delivery{}, err
	}
	defer tx.Rollback()

	// Сначала блокируем проект, чтобы повторно проверить HEAD после возможного ожидания.
	var projectID string
	err = tx.QueryRowContext(ctx, `
		SELECT p.id FROM projects p JOIN builds b ON b.project_id = p.id
		JOIN deliveries d ON d.build_id = b.id WHERE d.id = $1 FOR UPDATE OF p`, id).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return delivery{}, errDeliveryNotFound
	}
	if err != nil {
		return delivery{}, err
	}

	d, err := scanDelivery(tx.QueryRowContext(ctx, deliverySelect+" WHERE d.id = $1 FOR UPDATE OF d", id))
	if err != nil {
		return d, err
	}
	changed, err := d.apply(input)
	if err != nil {
		return d, err
	}
	if !changed {
		return d, tx.Commit()
	}
	err = tx.QueryRowContext(ctx, `
		UPDATE deliveries SET status = $2, attempts = $3, attempt_id = $4, last_error = $5,
		    next_attempt_at = $6, updated_at = statement_timestamp(),
		    published_at = CASE WHEN $2 = 'published' THEN statement_timestamp() ELSE NULL END
		WHERE id = $1 RETURNING updated_at, published_at`,
		d.ID, d.Status, d.Attempts, d.AttemptID, d.LastError, d.NextAttemptAt,
	).Scan(&d.UpdatedAt, &d.PublishedAt)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == "deliveries_single_publishing" {
		return d, errDeliveryConflict
	}
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}

// apply изменяет состояние только для нужной попытки. Последняя попытка остаётся
// в строке после её завершения, чтобы распознавать повторы и запоздавшие запросы.
func (d *delivery) apply(input deliveryPatch) (bool, error) {
	attempt := *input.Attempt
	sameID := sameString(input.AttemptID, d.AttemptID)
	sameAttempt := attempt == d.Attempts && sameID
	if input.Status != "publishing" && !sameAttempt {
		return false, errDeliveryConflict
	}

	switch input.Status {
	case "publishing":
		if sameAttempt {
			return false, nil
		}
		if attempt-1 != d.Attempts || sameID {
			break
		}
		if d.Status == "superseded" && !d.IsCurrent {
			return false, nil
		}
		if d.Status != "pending" {
			break
		}
		if !d.IsCurrent {
			d.Status = "superseded"
			return true, nil
		}
		if !d.ProjectEnabled || !d.ready {
			break
		}
		d.Status, d.Attempts, d.AttemptID = "publishing", attempt, input.AttemptID
		return true, nil
	case "review":
		if d.IsCurrent {
			break
		}
		if d.Status == "review" {
			return false, nil
		}
		if d.Status == "publishing" {
			reason := "Доставка устарела. Манифесты в удалённом репозитории отличаются, но ранее они могли быть опубликованы"
			d.Status, d.LastError = "review", &reason
			return true, nil
		}
	case "published":
		if d.Status == "published" {
			return false, nil
		}
		if d.Status == "publishing" || d.Status == "review" {
			// Сохраняем фактический результат даже после смены HEAD.
			d.Status, d.LastError = "published", nil
			return true, nil
		}
	case "pending":
		if d.Status == "publishing" {
			if input.RequireCurrent && !d.IsCurrent {
				break
			}
			d.Status = "pending"
			if !d.IsCurrent {
				d.Status = "superseded"
			}
			d.LastError, d.NextAttemptAt = input.LastError, *input.NextAttemptAt
			return true, nil
		}
		if (d.Status == "pending" || d.Status == "superseded") &&
			sameString(d.LastError, input.LastError) && d.NextAttemptAt.Equal(*input.NextAttemptAt) {
			return false, nil
		}
	case "superseded":
		if d.IsCurrent {
			break
		}
		switch d.Status {
		case "superseded":
			return false, nil
		case "review":
			d.Status, d.LastError = "superseded", nil
			return true, nil
		case "pending", "publishing":
			d.Status = "superseded"
			return true, nil
		}
	}
	return false, errDeliveryConflict
}
