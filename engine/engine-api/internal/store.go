package engineapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
)

var (
	errConflict = errors.New("конфликт конфигурации проекта или состояния отслеживаемой ветки")
	errNotFound = errors.New("проект не найден")
)

type project struct {
	ID               string  `json:"id"`
	RepoURL          string  `json:"repo_url"`
	ObservedSHA      *string `json:"observed_sha"`
	ObservedRevision int64   `json:"observed_revision"`
	Enabled          bool    `json:"-"`
	buildID          string
	lifecycle        string
}

type configuredProject struct {
	project
	Config         json.RawMessage `json:"config"`
	ConfigRevision int64           `json:"config_revision"`
}

type projectState struct {
	ID               string  `json:"id"`
	Enabled          bool    `json:"enabled"`
	SourceSHA        *string `json:"source_sha"`
	ObservedRevision int64   `json:"observed_revision"`
	ConfigRevision   int64   `json:"config_revision"`
	BuildStatus      *string `json:"build_status"`
}

func readProjectState(ctx context.Context, db *sql.DB, id string) (projectState, error) {
	var state projectState
	err := db.QueryRowContext(ctx, `
		SELECT p.id, p.enabled, p.observed_sha, p.observed_revision, p.config_revision, b.status
		FROM projects p
		LEFT JOIN source_events e ON e.project_id = p.id
		    AND e.observed_revision = p.observed_revision AND e.sha = p.observed_sha
		LEFT JOIN LATERAL (
          SELECT status FROM builds WHERE source_event_id=e.id AND project_id=p.id
             AND config_revision=p.config_revision ORDER BY sequence DESC LIMIT 1
        ) b ON true
		WHERE p.id = $1`, id).Scan(&state.ID, &state.Enabled, &state.SourceSHA,
		&state.ObservedRevision, &state.ConfigRevision, &state.BuildStatus)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return state, err
}

type observation struct {
	PreviousSHA      *string `json:"previous_sha"`
	PreviousRevision *int64  `json:"previous_revision"`
	SHA              string  `json:"sha"`
}

const projectColumns = "id, repo_url, observed_sha, observed_revision, enabled, lifecycle"
const configuredColumns = projectColumns + ", config, config_revision"

func registerProject(ctx context.Context, db *sql.DB, id, repoURL string, enabled bool, config *projectConfig) (configuredProject, bool, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return configuredProject{}, false, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return configuredProject{}, false, err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		INSERT INTO projects (id, repo_url, enabled, config, config_revision)
		VALUES ($1, $2, $3, $4::jsonb, 1) ON CONFLICT (id) DO NOTHING`, id, repoURL, enabled, string(data))
	if err != nil {
		return configuredProject{}, false, err
	}
	created, err := result.RowsAffected()
	if err != nil {
		return configuredProject{}, false, err
	}

	// INSERT мог ждать другую регистрацию или purge на уникальном ключе.
	// Новый снимок видит их результат, а запрещённая вставка откатится.
	p, err := readConfiguredProject(tx.QueryRowContext(ctx, "SELECT "+configuredColumns+`
		FROM projects WHERE id = $1 AND lifecycle = 'active'
		    AND NOT EXISTS (SELECT 1 FROM purged_project_ids WHERE id = $1)
		    AND repo_url = $2 AND enabled = $3 AND config = $4::jsonb`,
		id, repoURL, enabled, string(data)))
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, errConflict
	}
	if err != nil {
		return p, false, err
	}
	return p, created == 1, tx.Commit()
}

func readConfiguredProject(row *sql.Row) (configuredProject, error) {
	var p configuredProject
	var config []byte // До первой настройки проекта колонка может быть NULL.
	err := row.Scan(&p.ID, &p.RepoURL, &p.ObservedSHA, &p.ObservedRevision,
		&p.Enabled, &p.lifecycle, &config, &p.ConfigRevision)
	p.Config = config
	return p, err
}

func updateProjectConfig(ctx context.Context, db *sql.DB, id string, previousRevision int64, config *projectConfig) (configuredProject, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return configuredProject{}, err
	}
	defer tx.Rollback()

	p, err := readConfiguredProject(tx.QueryRowContext(ctx, "SELECT "+configuredColumns+" FROM projects WHERE id = $1 FOR UPDATE", id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, errNotFound
	}
	if err != nil {
		return p, err
	}
	if p.lifecycle != "active" || previousRevision != p.ConfigRevision {
		return p, errConflict
	}
	if p.Config != nil {
		var current projectConfig
		if err := json.Unmarshal(p.Config, &current); err != nil {
			return p, err
		}
		if current.Hostname != config.Hostname {
			return p, errConflict
		}
		for name := range current.Services {
			if _, exists := config.Services[name]; !exists {
				return p, errConflict
			}
		}
		if reflect.DeepEqual(current, *config) {
			return p, tx.Commit()
		}
	}

	data, err := json.Marshal(config)
	if err != nil {
		return p, err
	}
	p, err = readConfiguredProject(tx.QueryRowContext(ctx, `
		UPDATE projects SET config = $2::jsonb, config_revision = config_revision + 1, updated_at = now()
		WHERE id = $1 RETURNING `+configuredColumns, id, string(data)))
	if err != nil {
		return p, err
	}
	// Сохраняем исходный снимок, но повторять сборку с устаревшей конфигурацией нельзя.
	if _, err = tx.ExecContext(ctx, `UPDATE builds SET status='superseded',updated_at=now()
    WHERE project_id=$1 AND status='pending' AND sequence>1 AND config_revision<>$2`, id, p.ConfigRevision); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func readProject(row *sql.Row) (project, error) {
	var p project
	err := row.Scan(&p.ID, &p.RepoURL, &p.ObservedSHA, &p.ObservedRevision, &p.Enabled, &p.lifecycle)
	return p, err
}

type rowScanner interface {
	Scan(...any) error
}

func queryList[T any](ctx context.Context, db *sql.DB, query string, scan func(rowScanner) (T, error)) ([]T, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []T{} // Пустой список отдаём как [], а не null.
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func watcherProjects(ctx context.Context, db *sql.DB) ([]project, error) {
	const query = `
		SELECT id, repo_url, observed_sha, observed_revision
		FROM projects WHERE enabled AND lifecycle = 'active' ORDER BY id`
	return queryList(ctx, db, query, func(row rowScanner) (project, error) {
		var p project
		err := row.Scan(&p.ID, &p.RepoURL, &p.ObservedSHA, &p.ObservedRevision)
		return p, err
	})
}

func recordObservation(ctx context.Context, db *sql.DB, id string, input observation) (project, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return project{}, err
	}
	defer tx.Rollback()

	p, err := readProject(tx.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id = $1 FOR UPDATE", id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, errNotFound
	}
	if err != nil {
		return p, err
	}
	if !p.Enabled || p.lifecycle != "active" {
		return p, errConflict
	}

	previousRevision := *input.PreviousRevision
	sameHead := p.ObservedSHA != nil && *p.ObservedSHA == input.SHA
	switch {
	case previousRevision == p.ObservedRevision && sameString(input.PreviousSHA, p.ObservedSHA):
		if sameHead {
			return p, tx.Commit()
		}
	case previousRevision == p.ObservedRevision-1 && sameHead:
		// Повтор допустим только для перехода, который создал текущую ревизию.
		var replay bool
		err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (
			    SELECT 1 FROM source_events
			    WHERE project_id = $1 AND observed_revision = $2 AND sha = $3
			          AND previous_sha IS NOT DISTINCT FROM $4::text
			)`, id, p.ObservedRevision, input.SHA, input.PreviousSHA).Scan(&replay)
		if err != nil {
			return p, err
		}
		if replay {
			return p, tx.Commit()
		}
		return p, errConflict
	default:
		return p, errConflict
	}

	var eventID string
	err = tx.QueryRowContext(ctx, `
		WITH updated AS (
		    UPDATE projects
		    SET observed_sha = $2, observed_revision = observed_revision + 1, updated_at = now()
		    WHERE id = $1 RETURNING id, observed_revision
		)
		INSERT INTO source_events (id, project_id, previous_sha, sha, observed_revision)
		SELECT gen_random_uuid(), id, $3, $2, observed_revision FROM updated
		RETURNING id, observed_revision`, id, input.SHA, input.PreviousSHA).Scan(&eventID, &p.ObservedRevision)
	if err != nil {
		return p, err
	}
	if err := supersedePending(ctx, tx, id); err != nil {
		return p, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE deliveries d SET status = 'superseded', updated_at = now()
		FROM builds b JOIN source_events e ON e.id = b.source_event_id
		WHERE d.build_id = b.id AND b.project_id = $1 AND e.observed_revision <> $2
		  AND d.status = 'pending'`, id, p.ObservedRevision); err != nil {
		return p, err
	}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO builds (id, source_event_id, project_id, status, config_snapshot, config_revision)
		SELECT gen_random_uuid(), $2, id, 'pending', config, config_revision
		FROM projects WHERE id = $1 AND config IS NOT NULL RETURNING id`, id, eventID).Scan(&p.buildID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	p.ObservedSHA = &input.SHA
	return p, tx.Commit()
}

func supersedePending(ctx context.Context, tx *sql.Tx, projectID string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE builds SET status = 'superseded', updated_at = now()
		WHERE project_id = $1 AND status = 'pending'`, projectID)
	return err
}

func sameString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
