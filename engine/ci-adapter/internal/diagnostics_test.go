package ciadapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ratcker/OpenPage-n/engine/internal/buildlog"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestTektonDiagnostics(t *testing.T) {
	b := sampleBuild()
	run := pipelineRun(&b, "frontend")
	run.Object["status"] = map[string]any{
		"childReferences": []any{map[string]any{"name": "scan-run", "kind": "TaskRun"}},
		"conditions":      []any{map[string]any{"type": "Succeeded", "status": "False", "reason": "Failed"}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/scan-pod/log") {
			_, _ = w.Write([]byte("connection reset\nAuthorization: Bearer private-token\nOpenPage: critical policy denied\n"))
			return
		}
		if r.URL.Query().Get("labelSelector") != "tekton.dev/pipelineRun="+run.GetName() {
			t.Error("unexpected pod query")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.ReplaceAll(`{"apiVersion":"v1","kind":"PodList","items":[
    {"metadata":{"name":"scan-pod","ownerReferences":[{"kind":"TaskRun","controller":true,"name":"scan-run"}],"labels":{"tekton.dev/pipelineRun":"RUN"}},
     "status":{"containerStatuses":[{"name":"step-trivy","state":{"terminated":{"exitCode":42,"reason":"Error","message":"private-token"}}}]}},
    {"metadata":{"name":"unrelated","ownerReferences":[{"kind":"TaskRun","controller":true,"name":"other"}],"labels":{"tekton.dev/pipelineRun":"RUN"}},
     "status":{"reason":"Evicted"}}]}`, "RUN", run.GetName())))
	}))
	defer server.Close()
	c := &rest.Config{Host: server.URL}
	kube, err := dynamic.NewForConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	logs, err := newDiagnostics(c, kube)
	if err != nil {
		t.Fatal(err)
	}
	got := logs.collect(context.Background(), run, true)
	raw, _ := json.Marshal(got)
	if !got.Valid() || len(got) != 2 || got.Kind() != "permanent" || got[0].Stage != "scan" || got[0].ExitCode == nil || *got[0].ExitCode != 42 ||
		strings.Contains(string(raw), "private-token") || !strings.Contains(string(raw), "CRITICAL vulnerability blocked") {
		t.Fatalf("unexpected diagnostics: %s", raw)
	}
}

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
