package tests

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"
)

const deletionsPath = "/internal/v1/scheduler/deletions"

type deletionResponse struct {
	Services       []string   `json:"services"`
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	Ready          bool       `json:"ready"`
	CompletedSteps []string   `json:"completed_steps"`
	RequestedAt    *time.Time `json:"requested_at"`
	UpdatedAt      *time.Time `json:"updated_at"`
	CompletedAt    *time.Time `json:"completed_at"`
}

func TestProjectDeletionAuth(t *testing.T) {
	h := testHandler(nil)
	path := createPath + "/" + projectID
	for _, token := range []string{"", watcherTestToken, ciTestToken, schedulerTestToken} {
		expectStatus(t, request(h, "DELETE", path, token, ""), 401)
		expectStatus(t, request(h, "POST", path+"/purge", token, ""), 401)
		expectStatus(t, request(h, "GET", path+"/deletion", token, ""), 401)
	}
	for _, token := range []string{"", watcherTestToken, ciTestToken, platformTestToken} {
		expectStatus(t, request(h, "GET", deletionsPath, token, ""), 401)
		expectStatus(t, request(h, "PATCH", deletionsPath+"/"+projectID, token, `{"step":"gitops"}`), 401)
	}
	expectStatus(t, request(h, "DELETE", createPath+"/invalid", platformTestToken, ""), 400)
	expectStatus(t, request(h, "POST", createPath+"/invalid/purge", platformTestToken, ""), 400)
	expectStatus(t, request(h, "GET", createPath+"/invalid/deletion", platformTestToken, ""), 400)
	expectStatus(t, request(h, "PATCH", deletionsPath+"/invalid", schedulerTestToken, `{"step":"gitops"}`), 400)
	for _, body := range []string{`null`, `{}`, `{"step":"unknown"}`, `{"step":"gitops","extra":true}`, `{"step":"gitops"} {}`} {
		expectStatus(t, request(h, "PATCH", deletionsPath+"/"+projectID, schedulerTestToken, body), 400)
	}
}

func TestProjectDeletionMigration(t *testing.T) {
	db, migrations := testDB(t)
	if err := migrations.Migrate(6); err != nil {
		t.Fatal(err)
	}
	deliverySQL(t, db, "INSERT INTO projects (id, repo_url, enabled) VALUES ($1, $2, false)", projectID, repoURL)
	if err := migrations.Up(); err != nil {
		t.Fatal(err)
	}
	h := testHandler(db)
	state := readDeletion(t, getProjectDeletion(h, projectID), 200)
	if state.Status != "active" || state.Ready || state.RequestedAt != nil {
		t.Fatalf("migration changed existing project: %+v", state)
	}
	readDeletion(t, deleteProject(h, projectID), 202)
	if err := migrations.Migrate(6); err != nil {
		t.Fatal(err)
	}
	var enabled bool
	if err := db.QueryRow("SELECT enabled FROM projects WHERE id = $1", projectID).Scan(&enabled); err != nil || enabled {
		t.Fatalf("rollback removed or activated the project: enabled=%v err=%v", enabled, err)
	}
}

func TestProjectDeletionLifecycle(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, deleteProject(h, projectID), 404)
	expectStatus(t, getProjectDeletion(h, projectID), 404)
	expectStatus(t, confirmStep(h, projectID, "gitops"), 404)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postProject(h, disabledID, repoURL, true), 201)
	active := readDeletion(t, getProjectDeletion(h, projectID), 200)
	if active.ID != projectID || active.Status != "active" || active.Ready || len(active.CompletedSteps) != 0 ||
		active.CompletedSteps == nil || active.RequestedAt != nil || active.UpdatedAt != nil || active.CompletedAt != nil {
		t.Fatalf("unexpected active deletion state: %+v", active)
	}
	expectStatus(t, confirmStep(h, projectID, "gitops"), 409)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)

	deliverySQL(t, db, "ALTER TABLE builds ADD CONSTRAINT reject_superseding CHECK (status <> 'superseded')")
	expectStatus(t, deleteProject(h, projectID), 500)
	if d := readDeletion(t, getProjectDeletion(h, projectID), 200); !reflect.DeepEqual(d, active) {
		t.Fatalf("failed deletion changed the project: %+v", d)
	}
	assertBuildCounts(t, db, map[string]int{"pending": 1})
	deliverySQL(t, db, "ALTER TABLE builds DROP CONSTRAINT reject_superseding")

	first, second := concurrentRequests(
		func() *httptest.ResponseRecorder { return deleteProject(h, projectID) },
		func() *httptest.ResponseRecorder { return deleteProject(h, projectID) },
	)
	started := readDeletion(t, first, 202)
	if repeated := readDeletion(t, second, 202); !reflect.DeepEqual(started, repeated) {
		t.Fatalf("replayed deletion changed the receipt: %+v / %+v", started, repeated)
	}
	if started.Status != "deleting" || !started.Ready || started.RequestedAt == nil || started.UpdatedAt == nil ||
		!started.UpdatedAt.Equal(*started.RequestedAt) || started.CompletedAt != nil || len(started.CompletedSteps) != 0 {
		t.Fatalf("unexpected deleting state: %+v", started)
	}
	assertBuildCounts(t, db, map[string]int{"superseded": 1})
	resp := request(h, "GET", listPath, watcherTestToken, "")
	expectStatus(t, resp, 200)
	var projects []projectResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &projects); err != nil || len(projects) != 1 || projects[0].ID != disabledID {
		t.Fatalf("watcher received a deleting project or lost another project: %s (%v)", resp.Body, err)
	}
	expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 409)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 409)
	expectStatus(t, putConfig(h, projectID, 1, basicConfig), 409)
	expectStatus(t, postProject(h, projectID, repoURL, false), 409)
	assertState(t, db, shaA, 1, 1)

	h = testHandler(db)
	started.Services = []string{"frontend"}
	if got := listDeletions(t, h); !reflect.DeepEqual(got, []deletionResponse{started}) {
		t.Fatalf("deletion queue changed after restart: %+v", got)
	}
	expectStatus(t, confirmStep(h, projectID, "argocd"), 409)
	first, second = concurrentRequests(
		func() *httptest.ResponseRecorder { return confirmStep(h, projectID, "gitops") },
		func() *httptest.ResponseRecorder { return confirmStep(h, projectID, "gitops") },
	)
	progress := readDeletion(t, first, 200)
	if repeat := readDeletion(t, second, 200); !reflect.DeepEqual(progress, repeat) ||
		!slices.Equal(progress.CompletedSteps, []string{"gitops"}) || !progress.Ready {
		t.Fatalf("unexpected first checkpoint: %+v / %+v", progress, repeat)
	}
	expectStatus(t, confirmStep(h, projectID, "argocd"), 200)
	expectStatus(t, confirmStep(h, projectID, "ghcr"), 409)
	expectStatus(t, confirmStep(h, projectID, "namespace"), 200)
	expectStatus(t, confirmStep(h, projectID, "ghcr"), 200) // Ответ мог быть потерян.

	h = testHandler(db)
	done := readDeletion(t, getProjectDeletion(h, projectID), 200)
	if done.Status != "deleted" || done.Ready || done.RequestedAt == nil || done.UpdatedAt == nil || done.CompletedAt == nil ||
		!done.CompletedAt.Equal(*done.UpdatedAt) || !done.RequestedAt.Equal(*started.RequestedAt) ||
		!slices.Equal(done.CompletedSteps, []string{"gitops", "argocd", "namespace", "ghcr"}) {
		t.Fatalf("unexpected completed deletion: %+v", done)
	}
	for _, resp := range []*httptest.ResponseRecorder{
		deleteProject(h, projectID), confirmStep(h, projectID, "ghcr"), confirmStep(h, projectID, "gitops"),
	} {
		if got := readDeletion(t, resp, 200); !reflect.DeepEqual(got, done) {
			t.Fatalf("replay changed completed deletion: %+v", got)
		}
	}
	if got := listDeletions(t, h); len(got) != 0 {
		t.Fatalf("completed deletion was requeued: %+v", got)
	}
	expectStatus(t, postProject(h, projectID, repoURL, true), 409)
	assertState(t, db, shaA, 1, 1)
	assertBuildCounts(t, db, map[string]int{"superseded": 1})
}

func TestDeletionWaitsForRunningBuild(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	build := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
	if d := readDeletion(t, deleteProject(h, projectID), 202); d.Ready {
		t.Fatal("cleanup can run while a build is running")
	}
	expectStatus(t, confirmStep(h, projectID, "gitops"), 409)
	if len(listDeletions(t, h)) != 0 {
		t.Fatal("project queued for cleanup during active build")
	}
	assertBuildCounts(t, db, map[string]int{"running": 1, "superseded": 1})
	h = testHandler(db)
	if resumed := readClaim(t, request(h, "GET", buildsPath+"/running", ciTestToken, "")); resumed.ID != build.ID {
		t.Fatalf("the adapter cannot resume the build: %+v", resumed)
	}
	expectStatus(t, succeedBuild(h, build.ID), 200)
	expectStatus(t, succeedBuild(h, build.ID), 200)
	expectStatus(t, request(h, "GET", buildsPath+"/running", ciTestToken, ""), 204)
	assertBuildCounts(t, db, map[string]int{"succeeded": 1, "superseded": 1})
	assertDeliveryCounts(t, db, 0)
	if got := listDeletions(t, h); len(got) != 1 || got[0].ID != projectID || !got[0].Ready {
		t.Fatalf("cleanup not queued after build completion: %+v", got)
	}
}

func TestDeletionWaitsForPublishingAttempt(t *testing.T) {
	for _, status := range []string{"published", "superseded", "pending"} {
		t.Run(status, func(t *testing.T) {
			db, _ := testDB(t)
			h := testHandler(db)
			delivery := makePendingDelivery(t, h)
			start := attemptPatch("publishing", 1, firstAttemptID)
			readDelivery(t, patchDelivery(h, delivery.ID, start), 200)
			if d := readDeletion(t, deleteProject(h, projectID), 202); d.Ready {
				t.Fatal("cleanup can run during an active publication")
			}
			h = testHandler(db)
			resumed := soleDelivery(t, h)
			if resumed.ID != delivery.ID || resumed.Status != "publishing" || resumed.IsCurrent || resumed.ProjectEnabled {
				t.Fatalf("unexpected recovery state: %+v", resumed)
			}
			if replay := readDelivery(t, patchDelivery(h, delivery.ID, start), 200); !reflect.DeepEqual(replay, resumed) {
				t.Fatalf("replay changed existing attempt: %+v", replay)
			}
			expectStatus(t, patchDelivery(h, delivery.ID, attemptPatch("publishing", 2, nextAttemptID)), 409)
			expectStatus(t, confirmStep(h, projectID, "gitops"), 409)
			const deferAttempt = `{"status":"pending","attempt":1,"attempt_id":%q,"next_attempt_at":"2099-01-01T00:00:00Z"%s}`
			expectStatus(t, patchDelivery(h, delivery.ID, fmt.Sprintf(deferAttempt, firstAttemptID, `,"require_current":true`)), 409)
			if len(listDeletions(t, h)) != 0 || soleDelivery(t, h).Status != "publishing" {
				t.Fatal("an ambiguous publication was discarded")
			}

			body := attemptPatch(status, 1, firstAttemptID)
			wantStatus := status
			if status == "pending" {
				body = fmt.Sprintf(deferAttempt, firstAttemptID, "")
				wantStatus = "superseded"
			}
			done := readDelivery(t, patchDelivery(h, delivery.ID, body), 200)
			if done.Status != wantStatus || done.IsCurrent || done.ProjectEnabled {
				t.Fatalf("unexpected publication result: %+v", done)
			}
			if replay := readDelivery(t, patchDelivery(h, delivery.ID, body), 200); !reflect.DeepEqual(done, replay) {
				t.Fatalf("publication replay changed result: %+v", replay)
			}
			if len(listScheduler(t, h)) != 0 || len(listDeletions(t, h)) != 1 {
				t.Fatal("finished attempt did not release cleanup")
			}
			assertDeliveryCounts(t, db, 1)
		})
	}
}

func TestDeleteRacesWithBuildClaim(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	deleted, claimed := concurrentRequests(
		func() *httptest.ResponseRecorder { return deleteProject(h, projectID) },
		func() *httptest.ResponseRecorder { return request(h, "POST", claimPath, ciTestToken, "") },
	)
	state := readDeletion(t, deleted, 202)
	switch claimed.Code {
	case 200:
		if state.Ready {
			t.Fatal("claimed build did not block cleanup")
		}
		assertBuildCounts(t, db, map[string]int{"running": 1})
		expectStatus(t, succeedBuild(h, readClaim(t, claimed).ID), 200)
	case 204:
		if !state.Ready {
			t.Fatal("cleanup blocked without a claimed build")
		}
		assertBuildCounts(t, db, map[string]int{"superseded": 1})
	default:
		t.Fatalf("unexpected claim response: %d %s", claimed.Code, claimed.Body)
	}
	expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
	assertDeliveryCounts(t, db, 0)
}

func TestDeleteRacesWithPublicationStart(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	delivery := makePendingDelivery(t, h)
	deleted, publishing := concurrentRequests(
		func() *httptest.ResponseRecorder { return deleteProject(h, projectID) },
		func() *httptest.ResponseRecorder {
			return patchDelivery(h, delivery.ID, attemptPatch("publishing", 1, firstAttemptID))
		},
	)
	state := readDeletion(t, deleted, 202)
	result := readDelivery(t, publishing, 200)
	switch result.Status {
	case "publishing":
		if state.Ready || result.Attempts != 1 {
			t.Fatal("started publication did not block cleanup")
		}
		expectStatus(t, patchDelivery(h, delivery.ID, attemptPatch("published", 1, firstAttemptID)), 200)
	case "superseded":
		if !state.Ready || result.Attempts != 0 {
			t.Fatal("publication started after deletion")
		}
	default:
		t.Fatalf("unexpected publication result: %+v", result)
	}
	if len(listScheduler(t, h)) != 0 || len(listDeletions(t, h)) != 1 {
		t.Fatal("publication and cleanup queues did not converge")
	}
}

func TestDeleteRacesWithSuccessfulBuild(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	deleted, finished := concurrentRequests(
		func() *httptest.ResponseRecorder { return deleteProject(h, projectID) },
		func() *httptest.ResponseRecorder { return succeedBuild(h, b.ID) },
	)
	expectStatus(t, deleted, 202)
	expectStatus(t, finished, 200)
	assertBuildCounts(t, db, map[string]int{"succeeded": 1})
	var live int
	if err := db.QueryRow("SELECT count(*) FROM deliveries WHERE status <> 'superseded'").Scan(&live); err != nil || live != 0 {
		t.Fatalf("build created an eligible delivery: got %d, err=%v", live, err)
	}
	if len(listDeletions(t, h)) != 1 {
		t.Fatal("finished build did not release cleanup")
	}
}

func makePendingDelivery(t *testing.T, h http.Handler) deliveryResponse {
	t.Helper()
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	expectStatus(t, succeedBuild(h, b.ID), 200)
	return soleDelivery(t, h)
}

func concurrentRequests(first, second func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	start := make(chan struct{})
	a, b := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		a <- first()
	}()
	go func() {
		<-start
		b <- second()
	}()
	close(start)
	return <-a, <-b
}

func deleteProject(h http.Handler, id string) *httptest.ResponseRecorder {
	return request(h, "DELETE", createPath+"/"+id, platformTestToken, "")
}

func getProjectDeletion(h http.Handler, id string) *httptest.ResponseRecorder {
	return request(h, "GET", createPath+"/"+id+"/deletion", platformTestToken, "")
}

func confirmStep(h http.Handler, id, step string) *httptest.ResponseRecorder {
	return request(h, "PATCH", deletionsPath+"/"+id, schedulerTestToken, fmt.Sprintf(`{"step":%q}`, step))
}

func readDeletion(t *testing.T, resp *httptest.ResponseRecorder, status int) deletionResponse {
	t.Helper()
	expectStatus(t, resp, status)
	var d deletionResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &d); err != nil {
		t.Fatalf("invalid deletion response: %v", err)
	}
	return d
}

func listDeletions(t *testing.T, h http.Handler) []deletionResponse {
	t.Helper()
	resp := request(h, "GET", deletionsPath, schedulerTestToken, "")
	expectStatus(t, resp, 200)
	var items []deletionResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &items); err != nil || items == nil {
		t.Fatalf("expected deletion array: %s (%v)", resp.Body, err)
	}
	return items
}

func assertDeliveryCounts(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM deliveries").Scan(&count); err != nil || count != want {
		t.Fatalf("count of deliveries = %d, want %d, err=%v", count, want, err)
	}
}
