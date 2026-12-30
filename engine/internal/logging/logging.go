// Пакет logging задаёт общий формат журналов и связывает запросы одного прохода очереди.
package logging

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strconv"
)

func Setup(component string, out io.Writer) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(os.Getenv("ENGINE_LOG_LEVEL"))); err != nil {
		level = slog.LevelInfo
	}
	logger := slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			// Ошибки ОС включают локальные пути, иногда с данными конфигурации.
			if err, ok := a.Value.Any().(error); ok {
				var path *os.PathError
				var link *os.LinkError
				var command *exec.Error
				if errors.As(err, &path) || errors.As(err, &link) || errors.As(err, &command) {
					return slog.String(a.Key, Cause(err))
				}
			}
			if a.Value.Kind() == slog.KindDuration {
				if a.Key == "duration" {
					return slog.Float64("duration_ms", float64(a.Value.Duration().Microseconds())/1000)
				}
				return slog.String(a.Key, a.Value.Duration().String())
			}
			return a
		},
	}))
	slog.SetDefault(logger.With("component", component))
}

type requestKey struct{}
type projectKey struct{}

var requestID = regexp.MustCompile(`(?i)^([a-f0-9]{32}|[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12})$`)

// Не переносим произвольные значения входящего заголовка в журнал и ответы API.
func WithRequest(ctx context.Context, id string) context.Context {
	if !requestID.MatchString(id) {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return ctx
		}
		id = hex.EncodeToString(buf[:])
	}
	return context.WithValue(ctx, requestKey{}, id)
}

func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestKey{}).(string)
	return id
}

// Встроенные Helm и GitOps Writer наследуют поля попытки от планировщика.
// В самостоятельных командах им достаточно идентификатора проекта.
func WithProjectLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, projectKey{}, logger)
}

func Project(ctx context.Context, id string) *slog.Logger {
	if logger, ok := ctx.Value(projectKey{}).(*slog.Logger); ok {
		return logger
	}
	return slog.With("project_id", id)
}

// Текст ошибок внешних команд, файловой системы и клиентских библиотек может содержать секреты.
func Cause(err error) string {
	var exit *exec.ExitError
	var status interface{ HTTPStatus() int }
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	case errors.As(err, &exit):
		return "command_failed"
	case errors.As(err, &status):
		return "http_" + strconv.Itoa(status.HTTPStatus())
	default:
		return "operation_failed"
	}
}
