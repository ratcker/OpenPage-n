package tests

import (
	"net/http"
	"strings"
	"testing"

	"github.com/ratcker/OpenPage-n/engine/engine-api/internal"
	"gopkg.in/yaml.v3"
)

func TestSwaggerRoutes(t *testing.T) {
	enabled := engineapi.NewHandler(nil, platformTestToken, watcherTestToken, ciTestToken, schedulerTestToken, true)
	disabled := testHandler(nil)

	for _, file := range []struct {
		path, contentType string
		markers           []string
	}{
		{"/docs", "text/html", []string{"ОпенПейч Engine API", "openpage-docs-header", "/docs/mark.svg", "/docs/swagger-theme.css", "/docs/swagger-ui.css", "/docs/swagger-ui-bundle.js", "/docs/swagger-init.js"}},
		{"/docs/openapi.yaml", "application/yaml", []string{"openapi: 3.1.0", "title: ОпенПейч Engine API", createPath, listPath, listPath + "/{id}/observations", createPath + "/{id}/config", claimPath, buildsPath + "/running", buildsPath + "/{id}", "pipeline_runs", "pipeline_run_cleanup", "CIBearer", deliveriesPath, deliveriesPath + "/{id}", "SchedulerBearer", "attempt_id", createPath + "/{id}/deletion", createPath + "/{id}/purge", "operationId: purgeProject", deletionsPath, deletionsPath + "/{id}", "completed_steps"}},
		{"/docs/swagger-init.js", "text/javascript", []string{"SwaggerUIBundle", "/docs/openapi.yaml", "validatorUrl: null"}},
		{"/docs/swagger-ui-bundle.js", "text/javascript", []string{"SwaggerUIBundle"}},
		{"/docs/swagger-ui.css", "text/css", []string{".swagger-ui"}},
		{"/docs/swagger-theme.css", "text/css", []string{".openpage-docs-header", "--op-accent"}},
		{"/docs/mark.svg", "image/svg+xml", []string{"<svg", "openpage-mark"}},
	} {
		t.Run(file.path, func(t *testing.T) {
			resp := request(enabled, http.MethodGet, file.path, "", "")
			expectStatus(t, resp, http.StatusOK)
			if got := resp.Header().Get("Content-Type"); !strings.HasPrefix(got, file.contentType) {
				t.Errorf("Content-Type = %q, want %q", got, file.contentType)
			}
			body := resp.Body.String()
			if file.path == "/docs/openapi.yaml" {
				var document map[string]any
				if err := yaml.Unmarshal(resp.Body.Bytes(), &document); err != nil {
					t.Fatalf("invalid OpenAPI YAML: %v", err)
				}
			}
			for _, marker := range file.markers {
				if !strings.Contains(body, marker) {
					t.Errorf("missing %q", marker)
				}
			}
			expectStatus(t, request(disabled, http.MethodGet, file.path, "", ""), http.StatusNotFound)
		})
	}

	expectStatus(t, request(enabled, http.MethodGet, listPath, "", ""), http.StatusUnauthorized)
}

func TestSwaggerProjectBuilds(t *testing.T) {
	h := engineapi.NewHandler(nil, platformTestToken, watcherTestToken, ciTestToken, schedulerTestToken, true)
	resp := request(h, http.MethodGet, "/docs/openapi.yaml", "", "")
	expectStatus(t, resp, http.StatusOK)
	type operation struct {
		ID        string `yaml:"operationId"`
		Security  []map[string][]string
		Responses map[string]yaml.Node
	}
	var doc struct {
		Paths map[string]struct{ Get, Post operation }
	}
	if err := yaml.Unmarshal(resp.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	path := doc.Paths[createPath+"/{id}/builds"]
	for _, tc := range []struct {
		op    operation
		id    string
		codes []string
	}{
		{path.Get, "getProjectBuildHistory", []string{"200", "404"}},
		{path.Post, "rebuildProject", []string{"202", "409"}},
	} {
		if tc.op.ID != tc.id || len(tc.op.Security) != 1 || tc.op.Security[0]["PlatformBearer"] == nil {
			t.Errorf("missing operation or platform authorization for %s", tc.id)
		}
		for _, code := range tc.codes {
			if _, ok := tc.op.Responses[code]; !ok {
				t.Errorf("%s missing HTTP %s", tc.id, code)
			}
		}
	}
}
