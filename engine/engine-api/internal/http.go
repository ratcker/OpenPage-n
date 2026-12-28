package engineapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

const dbTimeout = 5 * time.Second

type api struct {
	db *sql.DB
}

// NewHandler регистрирует маршруты API и, при включении, документацию.
func NewHandler(db *sql.DB, platformToken, watcherToken, ciToken, schedulerToken string, docsEnabled bool) http.Handler {
	a := api{db: db}
	mux := http.NewServeMux()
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

type responseStatus struct {
	http.ResponseWriter
	status int
}

func (w *responseStatus) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func logRequest(pattern string, next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		resp := &responseStatus{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(resp, r)

		level := slog.LevelInfo
		switch {
		case resp.status >= 500:
			level = slog.LevelError
		case resp.status >= 400:
			level = slog.LevelWarn
		case r.Method == http.MethodGet || r.Method == http.MethodHead,
			r.Method == http.MethodPost && resp.status == http.StatusNoContent:
			// Чтение состояния и пустые ответы очереди оставляем для отладки.
			level = slog.LevelDebug
		}

		// В URL и теле запроса могут оказаться секреты. Пишем шаблон маршрута и проверенный UUID.
		logger := slog.Default()
		if !logger.Enabled(r.Context(), level) {
			return
		}
		if id := strings.ToLower(r.PathValue("id")); validate.UUID(id) {
			logger = logger.With("id", id)
		}
		logger.Log(r.Context(), level, "Запрос обработан", "route", pattern,
			"status", resp.status, "duration", time.Since(start))
	}
}

func withID(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !validate.UUID(strings.ToLower(id)) {
			writeError(w, http.StatusBadRequest, "id must be a UUID")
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
		writeError(w, http.StatusBadRequest, "id must be a UUID and repo_url must be a public HTTPS URL")
		return
	}
	if err := normalizeConfig(input.Config); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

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
		writeError(w, http.StatusBadRequest, "previous_revision must be nonnegative")
		return
	}
	if err := normalizeConfig(input.Config); err != nil {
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
		writeError(w, http.StatusBadRequest, "expected a nonnegative previous_revision and valid Git SHA values")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	p, err := recordObservation(ctx, a.db, id, input)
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
		writeError(w, http.StatusUnauthorized, "unauthorized")
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err == nil && decoder.Decode(new(json.RawMessage)) == io.EOF {
		return true
	}
	writeError(w, http.StatusBadRequest, "invalid JSON request")
	return false
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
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
		writeError(w, http.StatusServiceUnavailable, "database request timed out")
	default:
		writeError(w, http.StatusInternalServerError, "database request failed")
	}
}
