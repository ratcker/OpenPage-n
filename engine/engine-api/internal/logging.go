package engineapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

type responseStatus struct {
	http.ResponseWriter
	status int
	fields []any
	failed bool
}

func (w *responseStatus) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseStatus) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.failed = err != nil
	return n, err
}

// Обработчики дополняют одну запись запроса уже известными им идентификаторами.
func record(w http.ResponseWriter, fields ...any) {
	if resp, ok := w.(*responseStatus); ok {
		resp.fields = append(resp.fields, fields...)
	}
}

func logDatabaseError(w http.ResponseWriter, err error) {
	var pg *pq.Error
	var network net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		record(w, "error", "database_timeout")
	case errors.Is(err, context.Canceled):
		record(w, "error", "request_canceled")
	case errors.As(err, &pg):
		// Detail и Message PostgreSQL могут содержать значения полей и параметры запроса.
		record(w, "error", "postgres", "sqlstate", string(pg.Code))
	case errors.As(err, &network):
		record(w, "error", "database_connection")
	default:
		record(w, "error", "database_request_failed")
	}
}

func logRequest(pattern string, next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := logging.WithRequest(r.Context(), r.Header.Get("X-Request-ID"))
		id := logging.RequestID(ctx)
		w.Header().Set("X-Request-ID", id)
		resp := &responseStatus{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(resp, r.WithContext(ctx))

		level := slog.LevelInfo
		switch {
		case resp.status >= 500:
			level = slog.LevelError
		case resp.failed || resp.status >= 400:
			level = slog.LevelWarn
		case r.Method == http.MethodGet || r.Method == http.MethodHead || resp.status == http.StatusNoContent && r.Method == http.MethodPost:
			// Чтение состояния и пустые ответы очереди оставляем для отладки.
			level = slog.LevelDebug
		}
		if !slog.Default().Enabled(ctx, level) {
			return
		}
		// В журнал попадают шаблон маршрута и проверенный UUID, без адреса, тела и токенов.
		if value := strings.ToLower(r.PathValue("id")); validate.UUID(value) {
			key := "project_id"
			switch pattern {
			case "PATCH /internal/v1/ci/builds/{id}":
				key = "build_id"
			case "PATCH /internal/v1/scheduler/deliveries/{id}":
				key = "delivery_id"
			}
			record(resp, key, value)
		}
		record(resp, "event", "http.request", "request_id", id, "route", pattern,
			"status", resp.status, "duration", time.Since(start))
		slog.Log(ctx, level, "Запрос обработан", resp.fields...)
	}
}
