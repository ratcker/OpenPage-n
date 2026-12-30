package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/apiclient"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

func TestProjectEvent(t *testing.T) {
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	t.Setenv("ENGINE_LOG_LEVEL", "invalid")
	var output bytes.Buffer
	logging.Setup("deploy-scheduler", &output)
	ctx := logging.WithRequest(context.Background(), "private-header")
	const id = "61828ff3-5d35-4e49-8681-6f99a14c4ef8"
	logger := slog.With("request_id", logging.RequestID(ctx), "project_id", id, "attempt", 2)
	ctx = logging.WithProjectLogger(ctx, logger)
	project := logging.Project(ctx, id)
	project.Debug("private-debug")
	project.Warn("Ошибка публикации", "event", "delivery.unconfirmed", "duration", 1500*time.Microsecond,
		"error", &os.PathError{Op: "open", Path: "/private-path", Err: os.ErrPermission})
	var entry map[string]any
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "private") || entry["error"] != "permission_denied" ||
		entry["duration_ms"] != 1.5 || entry["attempt"] != float64(2) || entry["project_id"] != id ||
		entry["component"] != "deploy-scheduler" || entry["request_id"] != logging.RequestID(ctx) {
		t.Fatalf("unexpected event: %v", entry)
	}
}

func TestCauseNeverIncludesOriginalMessage(t *testing.T) {
	for err, want := range map[error]string{
		context.Canceled: "canceled", context.DeadlineExceeded: "timeout",
		os.ErrPermission: "permission_denied", os.ErrNotExist: "not_found",
		&exec.ExitError{Stderr: []byte("private-output")}: "command_failed",
		apiclient.StatusError(503):                        "http_503", errors.New("private"): "operation_failed",
	} {
		if got := logging.Cause(fmt.Errorf("private detail: %w", err)); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
