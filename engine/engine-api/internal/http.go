package engineapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
	strictjson "sigs.k8s.io/json"
)

const dbTimeout = 5 * time.Second

type api struct {
	db    *sql.DB
	probe chan struct{}
}

// NewHandler регистрирует маршруты API и, при включении, документацию.
func NewHandler(db *sql.DB, platformToken, watcherToken, ciToken, schedulerToken string, docsEnabled bool) http.Handler {
	a := api{db: db, probe: make(chan struct{}, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /readyz", logRequest("GET /readyz", http.HandlerFunc(a.ready)))
	handle := func(pattern, token string, handler http.HandlerFunc) {
		mux.Handle(pattern, logRequest(pattern, serviceAuth(token, handler)))
	}
	handle("POST /internal/v1/projects", platformToken, a.createProject)
	handle("DELETE /internal/v1/projects/{id}", platformToken, withID(a.deleteProject))
	handle("POST /internal/v1/projects/{id}/purge", platformToken, withID(a.purgeProject))
	handle("GET /internal/v1/projects/{id}/deletion", platformToken, withID(a.projectDeletion))
	handle("GET /internal/v1/projects/{id}/builds", platformToken, withID(a.history))
	handle("POST /internal/v1/projects/{id}/builds", platformToken, withID(a.rebuild))
	handle("GET /internal/v1/projects/{id}/state", platformToken, withID(a.projectState))
	handle("PUT /internal/v1/projects/{id}/config", platformToken, withID(a.configureProject))
	handle("GET /internal/v1/watcher/projects", watcherToken, a.listProjects)
	handle("POST /internal/v1/watcher/projects/{id}/observations", watcherToken, withID(a.observe))
	handle("POST /internal/v1/ci/builds/claim", ciToken, a.buildHandler(claimBuild))
	handle("GET /internal/v1/ci/builds/running", ciToken, a.buildHandler(findRunningBuild))
	handle("PATCH /internal/v1/ci/builds/{id}", ciToken, withID(a.patchBuild))
	handle("GET /internal/v1/scheduler/deliveries", schedulerToken, a.schedulerDeliveries)
	handle("PATCH /internal/v1/scheduler/deliveries/{id}", schedulerToken, withID(a.patchDelivery))
	handle("GET /internal/v1/scheduler/deletions", schedulerToken, a.schedulerDeletions)
	handle("PATCH /internal/v1/scheduler/deletions/{id}", schedulerToken, withID(a.patchDeletion))
	if docsEnabled {
		registerDocs(mux)
	}
	return mux
}

func (a api) ready(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if a.db == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if err := a.ping(ctx); err != nil {
		logDatabaseError(w, err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// Драйвер может продолжать ждать данные в сокете после отмены контекста.
// Ограничиваем и время ответа HTTP, и число зависших проверок на один экземпляр API.
func (a api) ping(ctx context.Context) error {
	select {
	case a.probe <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	done := make(chan error, 1)
	go func() {
		err := a.db.PingContext(ctx)
		<-a.probe
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func withID(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !validate.UUID(strings.ToLower(id)) {
			writeError(w, http.StatusBadRequest, "укажите id в формате UUID")
			return
		}
		next(w, r, id)
	}
}

func (a api) projectState(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	state, err := readProjectState(ctx, a.db, id)
	w.Header().Set("Cache-Control", "no-store")
	writeResult(w, http.StatusOK, state, err)
}

func (a api) createProject(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ID      string         `json:"id"`
		RepoURL string         `json:"repo_url"`
		Enabled *bool          `json:"enabled"`
		Config  *projectConfig `json:"config"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !validate.UUID(strings.ToLower(input.ID)) || !validate.RepositoryURL(input.RepoURL) {
		writeError(w, http.StatusBadRequest, "укажите id в формате UUID и публичный HTTPS-адрес репозитория в repo_url")
		return
	}
	if err := normalizeConfig(input.ID, input.Config); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	record(w, "project_id", strings.ToLower(input.ID), "services", len(input.Config.Services))
	enabled := input.Enabled == nil || *input.Enabled
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	p, created, err := registerProject(ctx, a.db, input.ID, input.RepoURL, enabled, input.Config)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeResult(w, status, p, err)
}

func (a api) configureProject(w http.ResponseWriter, r *http.Request, id string) {
	var input struct {
		PreviousRevision *int64         `json:"previous_revision"`
		Config           *projectConfig `json:"config"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.PreviousRevision == nil || *input.PreviousRevision < 0 {
		writeError(w, http.StatusBadRequest, "значение previous_revision не может быть отрицательным")
		return
	}
	if err := normalizeConfig(id, input.Config); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	p, err := updateProjectConfig(ctx, a.db, id, *input.PreviousRevision, input.Config)
	writeResult(w, http.StatusOK, p, err)
}

func (a api) listProjects(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	projects, err := watcherProjects(ctx, a.db)
	writeResult(w, http.StatusOK, projects, err)
}

func (a api) observe(w http.ResponseWriter, r *http.Request, id string) {
	var input observation
	if !readJSON(w, r, &input) {
		return
	}
	if input.PreviousRevision == nil || *input.PreviousRevision < 0 ||
		!validate.SHA(input.SHA) ||
		(input.PreviousSHA != nil && !validate.SHA(*input.PreviousSHA)) {
		writeError(w, http.StatusBadRequest, "укажите неотрицательное значение previous_revision и корректные SHA коммитов Git")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	p, err := recordObservation(ctx, a.db, id, input)
	if err == nil && p.buildID != "" {
		record(w, "build_id", p.buildID, "attempt", 1)
	}
	writeResult(w, http.StatusOK, p, err)
}

func serviceAuth(token string, next http.HandlerFunc) http.Handler {
	expected := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := r.Header.Values("Authorization")
		if len(headers) == 1 {
			scheme, value, _ := strings.Cut(headers[0], " ")
			actual := sha256.Sum256([]byte(value))
			if token != "" && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(expected[:], actual[:]) == 1 {
				next(w, r)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "требуется авторизация")
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	// Обычный декодер молча заменяет сервис при повторе ключа в services.
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err == nil {
		if violations, err := strictjson.UnmarshalStrict(data, dst); err == nil && len(violations) == 0 {
			return true
		}
	}
	writeError(w, http.StatusBadRequest, "не удалось разобрать JSON в запросе")
	return false
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		record(w, "response_failed", true)
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeResult(w http.ResponseWriter, status int, value any, err error) {
	switch {
	case err == nil && status == http.StatusNoContent:
		w.WriteHeader(status)
	case err == nil:
		writeJSON(w, status, value)
	case errors.Is(err, errConflict), errors.Is(err, errBuildConflict),
		errors.Is(err, errDeliveryConflict), errors.Is(err, errDeletionConflict), errors.Is(err, errPurgeConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errNotFound), errors.Is(err, errBuildNotFound), errors.Is(err, errDeliveryNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errImageDigests), errors.Is(err, errBuildService):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		logDatabaseError(w, err)
		writeError(w, http.StatusServiceUnavailable, "истекло время ожидания ответа от базы данных")
	default:
		logDatabaseError(w, err)
		writeError(w, http.StatusInternalServerError, "не удалось выполнить запрос к базе данных")
	}
}
