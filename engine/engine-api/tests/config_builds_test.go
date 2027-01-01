package tests

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const (
	buildsPath = "/internal/v1/ci/builds"
	claimPath  = buildsPath + "/claim"
	bothConfig = `{"hostname":"demo.example.org","services":{"frontend":{"dockerfile":"web/Dockerfile","port":80,"routes":["/"]},"backend":{"dockerfile":"Dockerfile","port":8000,"routes":["/api"]}}}`
	frontImage = "ghcr.io/example/frontend@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	backImage  = "ghcr.io/example/backend@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type configResponse struct {
	projectResponse
	ConfigRevision int64 `json:"config_revision"`
	Config         struct {
		Hostname string `json:"hostname"`
		Services map[string]struct {
			ID             string   `json:"id"`
			Routes         []string `json:"routes"`
			DatabaseAccess bool     `json:"database_access"`
			Dockerfile     string   `json:"dockerfile"`
			Context        string   `json:"context"`
			Port           int      `json:"port"`
		} `json:"services"`
		Secrets map[string]string `json:"secrets"`
	} `json:"config"`
}

type claimResponse struct {
	buildStateResponse
	SourceEventID  string          `json:"source_event_id"`
	ProjectID      string          `json:"project_id"`
	RepoURL        string          `json:"repo_url"`
	SHA            string          `json:"sha"`
	ConfigRevision int64           `json:"config_revision"`
	ConfigSnapshot json.RawMessage `json:"config_snapshot"`
}

type buildStateResponse struct {
	ID                 string            `json:"id"`
	Status             string            `json:"status"`
	PipelineRuns       map[string]string `json:"pipeline_runs"`
	ImageDigests       map[string]string `json:"image_digests"`
	PipelineRunCleanup map[string]bool   `json:"pipeline_run_cleanup"`
	FailedService      *string           `json:"failed_service"`
}

func TestConfigAndCIValidation(t *testing.T) {
	h := testHandler(nil)
	for _, config := range []string{
		`null`,
		`{"hostname":"домен.example.org","services":{"frontend":{"dockerfile":"Dockerfile"}}}`,
		`{"hostname":"demo.example.org","services":{}}`,
		strings.Replace(basicConfig, "frontend", "Worker", 1),
		strings.Replace(basicConfig, "frontend", "postgresql", 1),
		strings.Replace(basicConfig, "frontend", "localhost", 1),
		strings.Replace(basicConfig, "frontend", "kubernetes", 1),
		strings.Replace(basicConfig, "frontend", "1api", 1),
		strings.Replace(basicConfig, "frontend", "api-", 1),
		strings.Replace(basicConfig, "frontend", strings.Repeat("a", 64), 1),
		strings.Replace(bothConfig, "frontend", "backend", 1),
		strings.Replace(bothConfig, `"frontend":`, `"bot":{"dockerfile":"Dockerfile"},"frontend":`, 1),
		strings.Replace(bothConfig, `"/"`, `"/api/"`, 1),
		strings.Replace(bothConfig, `"/api"`, `"/api","/api"`, 1),
		strings.Replace(bothConfig, `"/api"`, `"/api/.."`, 1),
		strings.Replace(bothConfig, `"/api"`, `"/api?x"`, 1),
		strings.Replace(basicConfig, `"web/Dockerfile"`, `"Dockerfile","routes":["/"]`, 1),
		strings.Replace(basicConfig, `"web/Dockerfile"`, `"Dockerfile","database_access":true`, 1),
		strings.Replace(basicConfig, `"web/Dockerfile"`, `"Dockerfile","id":"custom"`, 1),
		strings.Replace(basicConfig, `"web/Dockerfile"`, `"Dockerfile","port":65536`, 1),
		strings.TrimSuffix(basicConfig, "}") + `,"postgresql":{"enabled":true},"env":{"DATABASE_URL":"override"}}`,
		strings.TrimSuffix(basicConfig, "}") + `,"env":{"DB_PASSWORD":"plaintext"}}`,
		strings.Replace(basicConfig, "web/Dockerfile", "../Dockerfile", 1),
		strings.Replace(basicConfig, `"web/Dockerfile"`, `"Dockerfile","context":"web/../../outside"`, 1),
		strings.Replace(basicConfig, `"web/Dockerfile"`, `"Dockerfile","port":0`, 1),
		strings.TrimSuffix(basicConfig, "}") + `,"env":{"TOKEN":"one"},"secrets":{"TOKEN":"plaintext"}}`,
		strings.TrimSuffix(basicConfig, "}") + `,"secrets":{"TOKEN":"plaintext"}}`,
		strings.TrimSuffix(basicConfig, "}") + `,"env":{"VAR":null}}`,
	} {
		body := fmt.Sprintf(`{"id":%q,"repo_url":%q,"config":%s}`, projectID, repoURL, config)
		resp := request(h, "POST", createPath, platformTestToken, body)
		expectStatus(t, resp, 400)
		if strings.Contains(resp.Body.String(), "plaintext") {
			t.Fatal("validation returned a supplied secret")
		}
	}
	configPath := createPath + "/" + projectID + "/config"
	expectStatus(t, request(h, "PUT", configPath, ciTestToken, "{}"), 401)
	expectStatus(t, request(h, "POST", claimPath, watcherTestToken, ""), 401)
	expectStatus(t, request(h, "GET", buildsPath+"/running", watcherTestToken, ""), 401)
	expectStatus(t, request(h, "PATCH", buildsPath+"/"+projectID, platformTestToken, "{}"), 401)
	for _, body := range []string{`{}`, `{"pipeline_run":"run-1"}`,
		`{"pipeline_runs":{"frontend":"Not Valid"}}`, `{"status":"pending"}`,
		`{"image_digests":{"frontend":"ghcr.io/example/frontend:latest"}}`,
		`{"pipeline_run_cleanup":{"frontend":false}}`} {
		expectStatus(t, request(h, "PATCH", buildsPath+"/"+projectID, ciTestToken, body), 400)
	}
}

func TestProjectConfigRevisions(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	// Конверт тестовый. Проверяем только сохранение ciphertext как непрозрачной строки.
	envelope := make([]byte, 2+256+16)
	envelope[0] = 1
	ciphertext := base64.StdEncoding.EncodeToString(envelope)
	config := strings.TrimSuffix(bothConfig, "}") + fmt.Sprintf(`,"secrets":{"TOKEN":%q}}`, ciphertext)
	config = strings.Replace(config, "demo.example.org", "Demo.Example.org", 1)
	const remote = "https://git.example.org/team/app.git"
	body := fmt.Sprintf(`{"id":%q,"repo_url":%q,"config":%s}`, projectID, remote, config)
	resp := request(h, "POST", createPath, platformTestToken, body)
	expectStatus(t, resp, 201)
	var result configResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	frontend, backend := result.Config.Services["frontend"], result.Config.Services["backend"]
	if result.ConfigRevision != 1 || result.Config.Hostname != "demo.example.org" || result.RepoURL != remote ||
		frontend.Context != "web" || frontend.Port != 80 || backend.Context != "." || backend.Port != 8000 ||
		result.Config.Secrets["TOKEN"] != ciphertext {
		t.Fatal("unexpected normalized project configuration")
	}
	expectStatus(t, request(h, "POST", createPath, platformTestToken, body), 200)
	expectStatus(t, putConfig(h, projectID, 1, strings.Replace(config, "Demo.Example.org", "other.example.org", 1)), 409)
	expectStatus(t, putConfig(h, projectID, 1, config), 200)
	expectStatus(t, putConfig(h, projectID, 1, strings.Replace(config, "frontend", "bot", 1)), 409)
	expectStatus(t, putConfig(h, projectID, 1, basicConfig), 409)
	expectStatus(t, putConfig(h, projectID, 1, bothConfig), 200)
	expectStatus(t, putConfig(h, projectID, 1, bothConfig), 409)
	expectStatus(t, putConfig(h, disabledID, 0, basicConfig), 404)
	assertBuildCounts(t, db, map[string]int{})
}

func TestBuildLifecycleAndSnapshot(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	runningPath := buildsPath + "/running"
	expectStatus(t, request(h, "GET", runningPath, ciTestToken, ""), 204)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
	assertBuildCounts(t, db, map[string]int{"pending": 1, "superseded": 1})
	expectStatus(t, putConfig(h, projectID, 1, bothConfig), 200)

	first := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	if first.SHA != shaB || first.RepoURL != repoURL || first.ProjectID != projectID ||
		first.ConfigRevision != 1 || first.Status != "running" || first.SourceEventID == "" || first.ID == "" ||
		!strings.Contains(string(first.ConfigSnapshot), "\"frontend\"") ||
		strings.Contains(string(first.ConfigSnapshot), "\"backend\"") {
		t.Fatalf("unexpected first claim: %+v", first)
	}
	if len(first.PipelineRuns) != 0 || len(first.ImageDigests) != 0 || len(first.PipelineRunCleanup) != 0 {
		t.Fatal("new build has nonempty CI state")
	}
	restarted := testHandler(db)
	recovered := readClaim(t, request(restarted, "GET", runningPath, ciTestToken, ""))
	if recovered.ID != first.ID || recovered.SourceEventID != first.SourceEventID ||
		string(recovered.ConfigSnapshot) != string(first.ConfigSnapshot) {
		t.Fatal("running endpoint did not return the claimed snapshot")
	}
	patch := func(id, body string, want int) buildStateResponse {
		t.Helper()
		resp := request(h, "PATCH", buildsPath+"/"+id, ciTestToken, body)
		if want == 200 {
			return readBuildState(t, resp)
		}
		expectStatus(t, resp, want)
		return buildStateResponse{}
	}
	patch(first.ID, `{"pipeline_runs":{"frontend":"front-run-1"}}`, 200)
	patch(first.ID, `{"pipeline_runs":{"frontend":"front-run-1"}}`, 200)
	patch(first.ID, `{"pipeline_runs":{"frontend":"front-run-2"}}`, 409)
	patch(first.ID, `{"pipeline_runs":{"backend":"back-run-1"}}`, 400)
	patch(first.ID, `{"pipeline_run_cleanup":{"frontend":false}}`, 400)
	patch(first.ID, `{"pipeline_run_cleanup":{"backend":true}}`, 400)
	patch(first.ID, `{"pipeline_run_cleanup":{"frontend":true},"status":"succeeded"}`, 409)
	patch(first.ID, fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, frontImage), 200)
	patch(first.ID, fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, frontImage), 200)
	patch(first.ID, fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, backImage), 409)
	patch(first.ID, fmt.Sprintf(`{"image_digests":{"backend":%q}}`, backImage), 400)
	patch(first.ID, `{"status":"succeeded"}`, 409)
	recovered = readClaim(t, request(h, "GET", runningPath, ciTestToken, ""))
	if recovered.PipelineRuns["frontend"] != "front-run-1" ||
		recovered.ImageDigests["frontend"] != frontImage || recovered.PipelineRunCleanup["frontend"] {
		t.Fatal("running endpoint lost intermediate state")
	}

	expectStatus(t, postObservation(h, projectID, shaB, 2, shaC), 200)
	expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	if _, err := db.ExecContext(ctx, "UPDATE builds SET config_snapshot = '{}' WHERE id = $1", first.ID); err == nil {
		t.Fatal("database allowed changing the snapshot")
	}
	firstDone := patch(first.ID, `{"pipeline_run_cleanup":{"frontend":true},"status":"succeeded"}`, 200)
	if firstDone.Status != "succeeded" || firstDone.ImageDigests["frontend"] != frontImage ||
		!firstDone.PipelineRunCleanup["frontend"] {
		t.Fatal("unexpected first terminal state")
	}
	patch(first.ID, `{"pipeline_run_cleanup":{"frontend":true},"status":"succeeded"}`, 200)
	patch(first.ID, `{"pipeline_runs":{"frontend":"front-run-1"}}`, 200)
	patch(first.ID, fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, frontImage), 200)
	patch(first.ID, `{"status":"failed"}`, 409)
	patch(first.ID, `{"pipeline_runs":{"backend":"new-run"}}`, 400)
	expectStatus(t, request(h, "GET", runningPath, ciTestToken, ""), 204)

	second := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	if second.SHA != shaC || second.ConfigRevision != 2 ||
		!strings.Contains(string(second.ConfigSnapshot), "\"backend\"") {
		t.Fatal("second claim did not use the next revision")
	}
	patch(second.ID, `{"status":"succeeded"}`, 409)
	patch(second.ID, `{"pipeline_run_cleanup":{"frontend":true}}`, 409)
	patch(second.ID, `{"pipeline_runs":{"frontend":"front-run-2"}}`, 200)
	patch(second.ID, fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, frontImage), 200)
	patch(second.ID, `{"pipeline_run_cleanup":{"frontend":true}}`, 200)
	patch(second.ID, `{"status":"succeeded"}`, 409)
	patch(second.ID, `{"pipeline_runs":{"backend":"front-run-2"}}`, 409)
	patch(second.ID, `{"pipeline_runs":{"backend":"back-run-2"}}`, 200)
	patch(second.ID, fmt.Sprintf(`{"image_digests":{"backend":%q}}`, backImage), 200)
	patch(second.ID, `{"status":"succeeded"}`, 409)
	recovered = readClaim(t, request(h, "GET", runningPath, ciTestToken, ""))
	if len(recovered.PipelineRuns) != 2 || len(recovered.ImageDigests) != 2 ||
		!recovered.PipelineRunCleanup["frontend"] || recovered.PipelineRunCleanup["backend"] {
		t.Fatal("running endpoint returned incorrect two-service state")
	}
	secondDone := patch(second.ID, `{"pipeline_run_cleanup":{"backend":true},"status":"succeeded"}`, 200)
	if secondDone.Status != "succeeded" || len(secondDone.ImageDigests) != 2 ||
		!secondDone.PipelineRunCleanup["backend"] {
		t.Fatal("two-service build did not finish correctly")
	}
	patch(second.ID, `{"status":"succeeded"}`, 200)
	patch(second.ID, fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, backImage), 409)
	expectStatus(t, request(h, "GET", runningPath, ciTestToken, ""), 204)
	expectStatus(t, request(h, "PATCH", buildsPath+"/"+disabledID, ciTestToken, `{"status":"failed"}`), 404)
	assertBuildCounts(t, db, map[string]int{"succeeded": 2, "superseded": 1})
}

func TestFailedBuildKeepsIntermediateResults(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, putConfig(h, projectID, 1, bothConfig), 200)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	build := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	path := buildsPath + "/" + build.ID
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"pipeline_runs":{"frontend":"front-failed"}}`), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken,
		fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, frontImage)), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"status":"failed"}`), 409)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"pipeline_run_cleanup":{"frontend":true}}`), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"failed_service":"backend"}`), 409)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"failed_service":"frontend"}`), 409)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"pipeline_runs":{"backend":"back-failed"}}`), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"failed_service":"backend"}`), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"failed_service":"backend"}`), 200)
	recovered := readClaim(t, request(h, "GET", buildsPath+"/running", ciTestToken, ""))
	if recovered.FailedService == nil || *recovered.FailedService != "backend" || recovered.PipelineRunCleanup["backend"] {
		t.Fatal("running build lost the failure or prematurely confirmed cleanup")
	}
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"status":"failed"}`), 409)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"pipeline_run_cleanup":{"backend":true}}`), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"status":"succeeded"}`), 409)
	resp := request(h, "PATCH", path, ciTestToken, `{"status":"failed"}`)
	expectStatus(t, resp, 200)
	state := readBuildState(t, resp)
	if state.Status != "failed" || state.ImageDigests["frontend"] != frontImage ||
		state.PipelineRuns["frontend"] != "front-failed" || !state.PipelineRunCleanup["frontend"] ||
		state.FailedService == nil || *state.FailedService != "backend" || !state.PipelineRunCleanup["backend"] {
		t.Fatal("failed build did not preserve intermediate state")
	}
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"status":"failed"}`), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken,
		fmt.Sprintf(`{"image_digests":{"backend":%q}}`, backImage)), 409)
	expectStatus(t, request(h, "GET", buildsPath+"/running", ciTestToken, ""), 204)
}

func TestConcurrentClaims(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	for _, id := range []string{projectID, disabledID} {
		expectStatus(t, postProject(h, id, repoURL, true), 201)
		expectStatus(t, postObservation(h, id, "", 0, shaA), 200)
	}
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 8)
	for range cap(responses) {
		go func() {
			<-start
			responses <- request(h, "POST", claimPath, ciTestToken, "")
		}()
	}
	close(start)
	claimed := 0
	for range cap(responses) {
		resp := <-responses
		if resp.Code == 200 {
			claimed++
		} else {
			expectStatus(t, resp, 204)
		}
	}
	if claimed != 1 {
		t.Fatalf("claimed %d builds, want 1", claimed)
	}
	assertBuildCounts(t, db, map[string]int{"pending": 1, "running": 1})
}

func TestClaimSkipsStalePendingBuilds(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	if _, err := db.ExecContext(ctx, `
		UPDATE builds SET status = CASE WHEN status = 'pending' THEN 'superseded' ELSE 'pending' END`); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
}

func TestPipelineRunMigration(t *testing.T) {
	db, migrations := testDB(t)
	if err := migrations.Migrate(3); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	if _, err := db.ExecContext(ctx,
		"INSERT INTO projects (id, repo_url, config, config_revision) VALUES ($1, $2, $3::jsonb, 1)",
		projectID, repoURL, basicConfig); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := db.QueryRowContext(ctx,
		"INSERT INTO source_events (id, project_id, sha, observed_revision) VALUES (gen_random_uuid(), $1, $2, 1) RETURNING id",
		projectID, shaA).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	var buildID string
	if err := db.QueryRowContext(ctx,
		"INSERT INTO builds (id, source_event_id, project_id, status, config_snapshot, config_revision, pipeline_run) VALUES (gen_random_uuid(), $1, $2, 'running', $3::jsonb, 1, 'legacy-run') RETURNING id",
		eventID, projectID, basicConfig).Scan(&buildID); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(); err != nil {
		t.Fatal(err)
	}
	var runs, digests, cleanup []byte
	if err := db.QueryRowContext(ctx,
		"SELECT pipeline_runs, image_digests, pipeline_run_cleanup FROM builds WHERE id = $1",
		buildID).Scan(&runs, &digests, &cleanup); err != nil {
		t.Fatal(err)
	}
	if string(runs) != `{"frontend": "legacy-run"}` ||
		string(digests) != `{}` ||
		string(cleanup) != `{"frontend": false}` {
		t.Fatalf("unexpected migrated CI state: runs=%s digests=%s cleanup=%s", runs, digests, cleanup)
	}
}

func TestUpgradePreservesExistingProjects(t *testing.T) {
	db, migrations := testDB(t)
	if err := migrations.Migrate(1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	if _, err := db.ExecContext(ctx, `INSERT INTO projects (id, repo_url) VALUES ($1, $2)`, projectID, repoURL); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(); err != nil {
		t.Fatal(err)
	}
	h := testHandler(db)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	expectStatus(t, putConfig(h, projectID, 0, basicConfig), 200)
	assertBuildCounts(t, db, map[string]int{})
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
	assertBuildCounts(t, db, map[string]int{"pending": 1})
}

func putConfig(h http.Handler, id string, revision int64, config string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"previous_revision":%d,"config":%s}`, revision, config)
	return request(h, "PUT", createPath+"/"+id+"/config", platformTestToken, body)
}

func readClaim(t *testing.T, resp *httptest.ResponseRecorder) claimResponse {
	t.Helper()
	expectStatus(t, resp, 200)
	var result claimResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func readBuildState(t *testing.T, resp *httptest.ResponseRecorder) buildStateResponse {
	t.Helper()
	expectStatus(t, resp, 200)
	var result buildStateResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func assertBuildCounts(t *testing.T, db *sql.DB, want map[string]int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	rows, err := db.QueryContext(ctx, `SELECT status, count(*) FROM builds GROUP BY status`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			t.Fatal(err)
		}
		got[status] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("build counts %v, want %v", got, want)
	}
}

func TestCustomServicesReleaseAndFailedUpdate(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	const config = `{"hostname":"demo.example.org","postgresql":{"enabled":true},"services":{
		"api":{"dockerfile":"http/Dockerfile","port":8000,"routes":["/api","/auth"]},
		"queue-worker":{"dockerfile":"jobs/Dockerfile","context":".","port":null,"database_access":true}
	}}`
	body := fmt.Sprintf(`{"id":%q,"repo_url":%q,"config":%s}`, projectID, repoURL, config)
	create := request(h, "POST", createPath, platformTestToken, body)
	expectStatus(t, create, 201)
	var result configResponse
	if err := json.Unmarshal(create.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	api, worker := result.Config.Services["api"], result.Config.Services["queue-worker"]
	if api.ID == "" || worker.ID == "" || api.ID == worker.ID || api.Port != 8000 || api.Context != "http" ||
		!reflect.DeepEqual(api.Routes, []string{"/api", "/auth"}) || api.DatabaseAccess ||
		worker.Context != "." || worker.Port != 0 || !worker.DatabaseAccess || len(worker.Routes) != 0 {
		t.Fatal("неверная конфигурация сервисов после регистрации")
	}
	expectStatus(t, request(h, "POST", createPath, platformTestToken, body), 200)
	update := putConfig(h, projectID, 1, strings.Replace(config, "8000", "8001", 1))
	expectStatus(t, update, 200)
	var updated configResponse
	if err := json.Unmarshal(update.Body.Bytes(), &updated); err != nil || updated.ConfigRevision != 2 ||
		updated.Config.Services["api"].ID != api.ID || updated.Config.Services["queue-worker"].ID != worker.ID {
		t.Fatal("при смене порта изменились идентификаторы сервисов")
	}
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	first := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	expectStatus(t, request(h, "PATCH", buildsPath+"/"+first.ID, ciTestToken, fmt.Sprintf(`{
		"pipeline_runs":{"api":"api-run","queue-worker":"worker-run"},
		"image_digests":{"api":%q,"queue-worker":%q},
		"pipeline_run_cleanup":{"api":true,"queue-worker":true},"status":"succeeded"}`, frontImage, backImage)), 200)
	d := soleDelivery(t, h)
	if d.SHA != shaA || d.ConfigRevision != 2 || len(d.ImageDigests) != 2 ||
		!strings.Contains(string(d.ConfigSnapshot), worker.ID) || !strings.Contains(string(d.ConfigSnapshot), api.ID) {
		t.Fatal("в доставке потерян снимок общей сборки")
	}
	for _, status := range []string{"publishing", "published"} {
		expectStatus(t, patchDelivery(h, d.ID, attemptPatch(status, 1, firstAttemptID)), 200)
	}

	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
	second := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	path := buildsPath + "/" + second.ID
	expectStatus(t, request(h, "PATCH", path, ciTestToken, fmt.Sprintf(`{
		"pipeline_runs":{"api":"api-next","queue-worker":"worker-next"},
		"image_digests":{"api":%q},"pipeline_run_cleanup":{"api":true}}`, frontImage)), 200)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"failed_service":"backend"}`), 400)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"failed_service":"queue-worker",
		"diagnostics":{"queue-worker":[{"stage":"build","reason":"Error","events":["Invalid Dockerfile"]}]}}`), 200)
	h = testHandler(db)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"status":"succeeded"}`), 409)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"pipeline_run_cleanup":{"queue-worker":true},"status":"failed"}`), 200)
	assertDeliveryCounts(t, db, 1)
	var published string
	if err := db.QueryRow("SELECT id FROM deliveries WHERE status='published'").Scan(&published); err != nil || published != d.ID {
		t.Fatal("ошибка сборки затронула предыдущую публикацию")
	}
	history := request(h, "GET", historyPath, platformTestToken, "")
	expectStatus(t, history, 200)
	if !strings.Contains(history.Body.String(), `"failed_service":"queue-worker"`) ||
		!strings.Contains(history.Body.String(), "Invalid Dockerfile") || strings.Contains(history.Body.String(), "config_snapshot") {
		t.Fatal("в истории отсутствует причина ошибки сервиса или раскрыт снимок сборки")
	}
	expectStatus(t, deleteProject(h, projectID), 202)
	items := listDeletions(t, h)
	if len(items) != 1 || !reflect.DeepEqual(items[0].Services, []string{"api", "queue-worker"}) {
		t.Fatal("в заявке на очистку указаны неверные сервисы")
	}
}
