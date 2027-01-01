package ciadapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sampleBuild() build {
	b := build{
		Attempt: 1,
		buildState: buildState{
			ID: "b67a7810-ccbc-4ed0-85d5-bd89b10d3bc8", Status: "running",
			PipelineRuns: map[string]string{}, ImageDigests: map[string]string{}, Cleanup: map[string]bool{},
		},
		ProjectID: "0812951a-c377-4045-8c09-83595bd5222d",
		RepoURL:   "https://github.com/example/project.git",
		SHA:       strings.Repeat("a", 40),
	}
	b.Config.Services = map[string]serviceConfig{
		"frontend": {Dockerfile: "web/Dockerfile", Context: "web"},
		"backend":  {Dockerfile: "Dockerfile", Context: "."},
	}
	return b
}

func testEngine(t *testing.T, handler http.HandlerFunc) *engineClient {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := newEngineClient(server.URL, "ci-token", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestEngineClientClaimAndPatch(t *testing.T) {
	var requests []string
	b := sampleBuild()
	c := testEngine(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer ci-token" {
			t.Error("no CI authorization")
		}
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusNoContent)
		case http.MethodPost:
			_ = json.NewEncoder(w).Encode(b)
		case http.MethodPatch:
			var patch buildPatch
			if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&patch) != nil ||
				patch.PipelineRuns["frontend"] != runName(b.ID, "frontend") {
				t.Error("invalid PipelineRun registration request")
			}
			// Одного статуса 200 недостаточно для подтверждения записи.
			_ = json.NewEncoder(w).Encode(b.buildState)
		}
	})
	got, err := c.nextBuild(context.Background())
	if err != nil || got == nil || got.ID != b.ID {
		t.Fatalf("claim returned %v, %v", got, err)
	}
	if err := c.patch(context.Background(), got, buildPatch{PipelineRuns: map[string]string{
		"frontend": runName(got.ID, "frontend"),
	}}); err == nil {
		t.Fatal("accepted unconfirmed update")
	}
	want := []string{"GET " + buildsPath + "/running", "POST " + buildsPath + "/claim", "PATCH " + buildsPath + "/" + b.ID}
	if !reflect.DeepEqual(requests, want) {
		t.Fatalf("requests = %v, want %v", requests, want)
	}
}

func TestEngineClientDoesNotClaimOnError(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTemporaryRedirect, http.StatusUnauthorized} {
		c := testEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != buildsPath+"/running" {
				t.Error("unexpected fallback or redirect")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Location", "/unexpected")
			w.WriteHeader(status)
		})
		if b, err := c.nextBuild(context.Background()); err == nil || b != nil {
			t.Fatalf("status %d: got %v, %v", status, b, err)
		}
	}
}

func TestBuildDoesNotUseRuntimeSettings(t *testing.T) {
	b := sampleBuild()
	if err := json.Unmarshal([]byte(`{"config_snapshot":{
		"services":{"frontend":{"dockerfile":"web/Dockerfile","context":"web","database_access":true}},
		"postgresql":{"enabled":true},"env":{"LOG_LEVEL":"runtime-only"},"secrets":{"TOKEN":"sealed-only"}
	}}`), &b); err != nil {
		t.Fatal(err)
	}
	pipeline := pipelineRun(&b, "frontend")
	b.localRegistry = "registry:5000"
	for _, run := range []any{pipeline, localBuildPod(&b, "frontend")} {
		data, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range []string{"runtime-only", "sealed-only", "db-credentials", "DB_PASSWORD", "DATABASE_URL", "database_access"} {
			if strings.Contains(string(data), marker) {
				t.Fatalf("в задание сборки попали настройки запуска: %s", marker)
			}
		}
	}
}
