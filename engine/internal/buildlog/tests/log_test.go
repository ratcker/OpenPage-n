package tests

import (
	"testing"

	"github.com/ratcker/OpenPage-n/engine/internal/buildlog"
)

func TestClassifyFailedStep(t *testing.T) {
	for _, tc := range []struct{ input, kind string }{
		{"npm error code ETIMEDOUT", "transient"}, {"unexpected EOF", "transient"}, {"TLS handshake timeout", "transient"},
		{"unknown instruction: RUNX\nconnection refused", "permanent"}, {"npm error code ERESOLVE", "permanent"},
		{"OpenPage: invalid build context", "permanent"}, {"OpenPage: invalid Dockerfile", "permanent"},
		{"x509: invalid certificate", "permanent"}, {"failed without a message", "unknown"},
	} {
		step := buildlog.Step{Stage: "build", Reason: "Error"}
		step.Add(tc.input)
		if got := (buildlog.Log{step}).Kind(); got != tc.kind {
			t.Errorf("%s: %s", tc.input, got)
		}
	}
}
