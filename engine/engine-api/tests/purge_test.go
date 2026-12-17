package tests

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func purgeProject(h http.Handler, id string) *httptest.ResponseRecorder {
	return request(h, "POST", createPath+"/"+id+"/purge", platformTestToken, "")
}

func finishCleanup(t *testing.T, h http.Handler) {
	t.Helper()
	expectStatus(t, deleteProject(h, projectID), 202)
	for _, step := range []string{"gitops", "argocd", "namespace", "ghcr"} {
		expectStatus(t, confirmStep(h, projectID, step), 200)
	}
}

func assertProjectRows(t *testing.T, db *sql.DB, id string, projects, events, builds, deliveries, purged int) {
	t.Helper()
	var got [5]int
	err := db.QueryRow(`
		SELECT (SELECT count(*) FROM projects WHERE id = $1),
		       (SELECT count(*) FROM source_events WHERE project_id = $1),
		       (SELECT count(*) FROM builds WHERE project_id = $1),
		       (SELECT count(*) FROM deliveries d JOIN builds b ON d.build_id = b.id WHERE b.project_id = $1),
		       (SELECT count(*) FROM purged_project_ids WHERE id = $1)`, id).
		Scan(&got[0], &got[1], &got[2], &got[3], &got[4])
	if err != nil {
		t.Fatal(err)
	}
	if want := [5]int{projects, events, builds, deliveries, purged}; got != want {
		t.Fatalf("%s: projects/events/builds/deliveries/purged = %v, want %v", id, got, want)
	}
}

func TestPurgeProjectHistoryAndLateRequests(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	d, other := createTwoDeliveries(t, h)
	if d.ProjectID != projectID {
		d, other = other, d
	}
	expectStatus(t, patchDelivery(h, d.ID, attemptPatch("publishing", 1, firstAttemptID)), 200)
	published := attemptPatch("published", 1, firstAttemptID)
	expectStatus(t, patchDelivery(h, d.ID, published), 200)
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
	build := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	failAttempt(t, h, build.ID, "Network timeout")
	finishCleanup(t, h)
	assertProjectRows(t, db, projectID, 1, 2, 3, 1, 0)

	resp := purgeProject(h, projectID)
	expectStatus(t, resp, 204)
	if resp.Body.Len() != 0 {
		t.Fatal("expected empty purge response")
	}
	h = testHandler(db)
	expectStatus(t, purgeProject(h, projectID), 204)
	expectStatus(t, request(h, "GET", createPath+"/"+projectID+"/state", platformTestToken, ""), 404)
	for _, resp := range []*httptest.ResponseRecorder{
		getProjectDeletion(h, projectID), deleteProject(h, projectID), confirmStep(h, projectID, "ghcr"),
	} {
		got := readDeletion(t, resp, 200)
		want := deletionResponse{ID: projectID, Status: "deleted", CompletedSteps: []string{"gitops", "argocd", "namespace", "ghcr"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("unexpected deletion receipt after purge: %+v", got)
		}
	}
	expectStatus(t, postProject(h, strings.ToUpper(projectID), repoURL, true), 409)
	expectStatus(t, postObservation(h, projectID, shaB, 2, shaC), 404)
	expectStatus(t, putConfig(h, projectID, 1, basicConfig), 404)
	expectStatus(t, succeedBuild(h, d.BuildID), 404)
	expectStatus(t, patchDelivery(h, d.ID, published), 404)
	assertProjectRows(t, db, projectID, 0, 0, 0, 0, 1)
	assertProjectRows(t, db, other.ProjectID, 1, 1, 1, 1, 0)
	if !reflect.DeepEqual(soleDelivery(t, h), other) {
		t.Fatal("purge changed another project's delivery")
	}
}

func TestPurgeRequiresCompletedCleanup(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, purgeProject(h, projectID), 404)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, purgeProject(h, projectID), 409)
	expectStatus(t, postProject(h, disabledID, repoURL, false), 201)
	expectStatus(t, purgeProject(h, disabledID), 409)
	expectStatus(t, deleteProject(h, projectID), 202)
	for _, step := range []string{"gitops", "argocd", "namespace", "ghcr"} {
		expectStatus(t, purgeProject(h, projectID), 409)
		expectStatus(t, confirmStep(h, projectID, step), 200)
	}
	expectStatus(t, purgeProject(h, projectID), 204)
	assertProjectRows(t, db, disabledID, 1, 0, 0, 0, 0)
}

func TestPurgeRejectsUnfinishedWork(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	d := makePendingDelivery(t, h)
	finishCleanup(t, h)

	// Проверка на случай несогласованных данных даже при lifecycle = deleted.
	for _, status := range []string{"pending", "running"} {
		deliverySQL(t, db, "UPDATE builds SET status = $2 WHERE id = $1", d.BuildID, status)
		expectStatus(t, purgeProject(h, projectID), 409)
	}
	deliverySQL(t, db, "UPDATE builds SET status = 'succeeded', pipeline_run_cleanup = '{}' WHERE id = $1", d.BuildID)
	expectStatus(t, purgeProject(h, projectID), 409)
	deliverySQL(t, db, `UPDATE builds SET pipeline_run_cleanup = '{"frontend":true}' WHERE id = $1`, d.BuildID)
	for _, status := range []string{"pending", "publishing", "review"} {
		deliverySQL(t, db, `UPDATE deliveries SET status = $2, attempts = 1, attempt_id = $3, last_error = 'unknown'
			WHERE id = $1`, d.ID, status, firstAttemptID)
		expectStatus(t, purgeProject(h, projectID), 409)
	}
	assertProjectRows(t, db, projectID, 1, 1, 1, 1, 0)
	expectStatus(t, patchDelivery(h, d.ID, attemptPatch("superseded", 1, firstAttemptID)), 200)
	expectStatus(t, purgeProject(h, projectID), 204)
}

func TestPurgeRollsBackOnFailure(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	makePendingDelivery(t, h)
	finishCleanup(t, h)
	deliverySQL(t, db, "CREATE TABLE held (id UUID REFERENCES projects(id))")
	deliverySQL(t, db, "INSERT INTO held VALUES ($1)", projectID)
	expectStatus(t, purgeProject(h, projectID), 500)
	assertProjectRows(t, db, projectID, 1, 1, 1, 1, 0)
	deliverySQL(t, db, "DROP TABLE held")
	expectStatus(t, purgeProject(h, projectID), 204)
}

func TestPurgeConcurrentRequests(t *testing.T) {
	for _, race := range []string{"purge", "registration"} {
		t.Run(race, func(t *testing.T) {
			db, h := observedProject(t)
			finishCleanup(t, h)
			purge := func() *httptest.ResponseRecorder { return purgeProject(h, projectID) }
			other, want := purge, 204
			if race == "registration" {
				other = func() *httptest.ResponseRecorder { return postProject(h, projectID, repoURL, true) }
				want = 409
			}
			first, second := concurrentRequests(purge, other)
			expectStatus(t, first, 204)
			expectStatus(t, second, want)
			assertProjectRows(t, db, projectID, 0, 0, 0, 0, 1)
		})
	}
}

func TestPurgeRacesWithLastCleanupStep(t *testing.T) {
	db, h := observedProject(t)
	expectStatus(t, deleteProject(h, projectID), 202)
	for _, step := range []string{"gitops", "argocd", "namespace"} {
		expectStatus(t, confirmStep(h, projectID, step), 200)
	}
	purged, confirmed := concurrentRequests(
		func() *httptest.ResponseRecorder { return purgeProject(h, projectID) },
		func() *httptest.ResponseRecorder { return confirmStep(h, projectID, "ghcr") },
	)
	if d := readDeletion(t, confirmed, 200); d.Status != "deleted" || d.CompletedAt == nil {
		t.Fatal("lost final cleanup confirmation")
	}
	if purged.Code == 409 {
		assertProjectRows(t, db, projectID, 1, 1, 1, 0, 0)
		purged = purgeProject(h, projectID)
	}
	expectStatus(t, purged, 204)
	assertProjectRows(t, db, projectID, 0, 0, 0, 0, 1)
}
