package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

const (
	deliveriesPath = "/internal/v1/scheduler/deliveries"
	firstAttemptID = "f542ec98-9ade-419e-8234-eca2ac2061af"
	nextAttemptID  = "a7b4f953-8453-420c-a929-26f7f6650494"
)

type deliveryResponse struct {
	ID               string            `json:"id"`
	BuildID          string            `json:"build_id"`
	ProjectID        string            `json:"project_id"`
	SHA              string            `json:"sha"`
	ObservedRevision int64             `json:"observed_revision"`
	ConfigRevision   int64             `json:"config_revision"`
	ConfigSnapshot   json.RawMessage   `json:"config_snapshot"`
	ImageDigests     map[string]string `json:"image_digests"`
	Status           string            `json:"status"`
	Attempts         int               `json:"attempts"`
	AttemptID        *string           `json:"attempt_id"`
	LastError        *string           `json:"last_error"`
	NextAttemptAt    time.Time         `json:"next_attempt_at"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
	PublishedAt      *time.Time        `json:"published_at"`
	IsCurrent        bool              `json:"is_current"`
	ProjectEnabled   bool              `json:"project_enabled"`
}

func TestSchedulerAuthAndValidation(t *testing.T) {
	h := testHandler(nil)
	path := deliveriesPath + "/" + projectID
	for _, token := range []string{"", ciTestToken, watcherTestToken, platformTestToken} {
		expectStatus(t, request(h, "GET", deliveriesPath, token, ""), 401)
		expectStatus(t, request(h, "PATCH", path, token, "{}"), 401)
	}
	expectStatus(t, request(h, "GET", listPath, schedulerTestToken, ""), 401)
	expectStatus(t, request(h, "POST", claimPath, schedulerTestToken, ""), 401)
	expectStatus(t, request(h, "POST", createPath, schedulerTestToken, "{}"), 401)
	expectStatus(t, request(h, "PATCH", deliveriesPath+"/invalid", schedulerTestToken, "{}"), 400)
	expectStatus(t, request(h, "GET", deliveriesPath+"?status=review", platformTestToken, ""), 401)
	expectStatus(t, request(h, "GET", deliveriesPath+"?status=unknown", schedulerTestToken, ""), 400)
	for _, body := range []string{
		`{}`, `null`, `{"status":"running","attempt":1}`, `{"status":"publishing","attempt":0}`,
		`{"status":"publishing","attempt":1,"attempt_id":"wrong"}`,
		`{"status":"pending","attempt":1,"attempt_id":"f542ec98-9ade-419e-8234-eca2ac2061af"}`,
		`{"status":"published","attempt":1,"attempt_id":"f542ec98-9ade-419e-8234-eca2ac2061af","last_error":"wrong"}`,
		`{"status":"superseded","attempt":0,"unexpected":true}`,
	} {
		expectStatus(t, request(h, "PATCH", path, schedulerTestToken, body), 400)
	}
}

func TestDeliveryCreationIsAtomicAndUsesObservedRevision(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))

	deliverySQL(t, db, "ALTER TABLE deliveries ADD CONSTRAINT reject_pending CHECK (status <> 'pending')")
	expectStatus(t, succeedBuild(h, b.ID), 500)
	assertBuildCounts(t, db, map[string]int{"running": 1})
	if got := listScheduler(t, h); len(got) != 0 {
		t.Fatalf("delivery survived a rolled back build: %+v", got)
	}
	deliverySQL(t, db, "ALTER TABLE deliveries DROP CONSTRAINT reject_pending")
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { results <- succeedBuild(h, b.ID) }()
	}
	for range 2 {
		expectStatus(t, <-results, 200)
	}
	d := soleDelivery(t, h)
	if d.BuildID != b.ID || d.ProjectID != projectID || d.SHA != shaA || d.Status != "pending" ||
		d.ObservedRevision != 1 || d.ConfigRevision != 1 || string(d.ConfigSnapshot) != string(b.ConfigSnapshot) ||
		d.ImageDigests["frontend"] != frontImage || d.Attempts != 0 || d.AttemptID != nil ||
		d.LastError != nil || d.PublishedAt != nil || !d.IsCurrent || !d.ProjectEnabled ||
		d.NextAttemptAt.IsZero() || d.CreatedAt.IsZero() || d.UpdatedAt.IsZero() {
		t.Fatalf("unexpected delivery: %+v", d)
	}

	expectStatus(t, putConfig(h, projectID, 1, bothConfig), 200)
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaA), 200)
	if got := soleDelivery(t, h); got.ID != d.ID || got.ConfigRevision != 1 || !got.IsCurrent {
		t.Fatalf("configuration change affected delivery: %+v", got)
	}
	expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
	stale := readDelivery(t, patchDelivery(h, d.ID, attemptPatch("publishing", 1, firstAttemptID)), 200)
	if stale.Status != "superseded" || stale.Attempts != 0 || stale.IsCurrent {
		t.Fatalf("started a stale pending delivery: %+v", stale)
	}
	readDelivery(t, patchDelivery(h, d.ID, `{"status":"superseded","attempt":0}`), 200)

	// Return to the same SHA while the next build is running, then finish that build.
	b = readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	expectStatus(t, postObservation(h, projectID, shaB, 2, shaA), 200)
	expectStatus(t, request(h, "PATCH", buildsPath+"/"+b.ID, ciTestToken, fmt.Sprintf(
		`{"pipeline_runs":{"frontend":"front-run","backend":"back-run"},
		  "image_digests":{"frontend":%q,"backend":%q},
		  "pipeline_run_cleanup":{"frontend":true,"backend":true},"status":"succeeded"}`, frontImage, backImage)), 200)
	if len(listScheduler(t, h)) != 0 {
		t.Fatal("old revisions are eligible for delivery")
	}
	var status string
	err := db.QueryRow("SELECT status FROM deliveries WHERE build_id = $1", b.ID).Scan(&status)
	if err != nil || status != "superseded" {
		t.Fatalf("late build delivery: status=%q err=%v", status, err)
	}
}

func TestDeliveryRetryReleasesQueueAndFencesOldAttempts(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	a, b := createTwoDeliveries(t, h)
	first := attemptPatch("publishing", 1, firstAttemptID)

	deliverySQL(t, db, "UPDATE projects SET enabled = false WHERE id = $1", a.ProjectID)
	expectStatus(t, patchDelivery(h, a.ID, first), 409)
	if got := soleDelivery(t, h); got.ID != b.ID {
		t.Fatalf("disabled project remained eligible: %+v", got)
	}
	deliverySQL(t, db, "UPDATE projects SET enabled = true WHERE id = $1", a.ProjectID)
	replies := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { replies <- patchDelivery(h, a.ID, first) }()
	}
	started := readDelivery(t, <-replies, 200)
	replay := readDelivery(t, <-replies, 200)
	if replay.Attempts != 1 || !replay.UpdatedAt.Equal(started.UpdatedAt) ||
		replay.AttemptID == nil || *replay.AttemptID != firstAttemptID {
		t.Fatalf("replay changed the attempt: %+v", replay)
	}
	expectStatus(t, patchDelivery(h, a.ID, attemptPatch("publishing", 1, nextAttemptID)), 409)
	recovered := listScheduler(t, testHandler(db))
	if len(recovered) != 2 || recovered[0].ID != a.ID || recovered[0].Status != "publishing" ||
		recovered[0].AttemptID == nil || *recovered[0].AttemptID != firstAttemptID || recovered[1].ID != b.ID {
		t.Fatalf("unexpected state after handler restart: %+v", recovered)
	}

	deferAttempt := fmt.Sprintf(`{"status":"pending","attempt":1,"attempt_id":%q,
		"last_error":"permission deferred","next_attempt_at":"2099-11-29T12:05:00.123456789Z"}`, firstAttemptID)
	pending := readDelivery(t, patchDelivery(h, a.ID, deferAttempt), 200)
	retryReplay := readDelivery(t, patchDelivery(h, a.ID, deferAttempt), 200)
	if pending.Status != "pending" || pending.Attempts != 1 || pending.LastError == nil ||
		*pending.LastError != "permission deferred" || pending.NextAttemptAt.Nanosecond() != 123456000 ||
		!retryReplay.UpdatedAt.Equal(pending.UpdatedAt) {
		t.Fatalf("unexpected deferred delivery: %+v", pending)
	}
	if got := readDelivery(t, patchDelivery(h, a.ID, first), 200); got.Status != "pending" || got.Attempts != 1 {
		t.Fatalf("start replay reserved a deferred delivery: %+v", got)
	}
	second := attemptPatch("publishing", 2, nextAttemptID)
	expectStatus(t, patchDelivery(h, a.ID, second), 409)
	if got := soleDelivery(t, h); got.ID != b.ID {
		t.Fatal("deferred delivery blocked the other project")
	}
	readDelivery(t, patchDelivery(h, b.ID, first), 200)
	published := readDelivery(t, patchDelivery(h, b.ID, attemptPatch("published", 1, firstAttemptID)), 200)
	if published.PublishedAt == nil {
		t.Fatal("missing published_at")
	}

	deliverySQL(t, db, "UPDATE deliveries SET next_attempt_at = now() - interval '1 minute' WHERE id = $1", a.ID)
	next := readDelivery(t, patchDelivery(h, a.ID, second), 200)
	if next.Status != "publishing" || next.Attempts != 2 {
		t.Fatalf("unexpected second attempt: %+v", next)
	}
	expectStatus(t, patchDelivery(h, a.ID, first), 409)
	expectStatus(t, patchDelivery(h, a.ID, attemptPatch("published", 1, firstAttemptID)), 409)
	expectStatus(t, patchDelivery(h, a.ID, deferAttempt), 409)
	done := readDelivery(t, patchDelivery(h, a.ID, attemptPatch("published", 2, nextAttemptID)), 200)
	if done.Status != "published" || done.LastError != nil || done.PublishedAt == nil || done.Attempts != 2 {
		t.Fatalf("unexpected success: %+v", done)
	}
}

func TestDeliveryReviewOnlyHoldsTheAffectedProject(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	a, b := createTwoDeliveries(t, h)
	start := attemptPatch("publishing", 1, firstAttemptID)
	review := attemptPatch("review", 1, firstAttemptID)
	readDelivery(t, patchDelivery(h, a.ID, start), 200)
	expectStatus(t, patchDelivery(h, a.ID, review), 409)
	expectStatus(t, postObservation(h, a.ProjectID, shaA, 1, shaB), 200)
	build := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	expectStatus(t, succeedBuild(h, build.ID), 200)
	var newer deliveryResponse
	for _, d := range listScheduler(t, h) {
		if d.BuildID == build.ID {
			newer = d
		}
	}
	if newer.ID == "" {
		t.Fatal("missing next delivery")
	}

	expectStatus(t, patchDelivery(h, a.ID, attemptPatch("review", 1, nextAttemptID)), 409)
	held := readDelivery(t, patchDelivery(h, a.ID, review), 200)
	replayed := readDelivery(t, patchDelivery(h, a.ID, review), 200)
	if held.Status != "review" || held.LastError == nil || held.PublishedAt != nil ||
		held.Attempts != 1 || held.AttemptID == nil || *held.AttemptID != firstAttemptID ||
		!replayed.UpdatedAt.Equal(held.UpdatedAt) {
		t.Fatalf("lost ambiguous attempt: %+v", held)
	}
	h = testHandler(db)
	if got := soleDelivery(t, h); got.ID != b.ID {
		t.Fatalf("wrong project held: %+v", got)
	}
	expectStatus(t, patchDelivery(h, newer.ID, start), 409)
	expectStatus(t, patchDelivery(h, a.ID, attemptPatch("publishing", 2, nextAttemptID)), 409)
	readDelivery(t, patchDelivery(h, b.ID, start), 200)
	success := attemptPatch("published", 1, firstAttemptID)
	readDelivery(t, patchDelivery(h, b.ID, success), 200)

	resp := request(h, "GET", deliveriesPath+"?status=review", schedulerTestToken, "")
	expectStatus(t, resp, 200)
	var reviews []deliveryResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &reviews); err != nil || len(reviews) != 1 ||
		reviews[0].ID != a.ID || reviews[0].Status != "review" {
		t.Fatalf("review missing after another publication: %s (%v)", resp.Body, err)
	}
	expectStatus(t, patchDelivery(h, a.ID, attemptPatch("published", 1, nextAttemptID)), 409)
	confirmed := readDelivery(t, patchDelivery(h, a.ID, success), 200)
	if confirmed.PublishedAt == nil || confirmed.LastError != nil || soleDelivery(t, h).ID != newer.ID {
		t.Fatal("confirmed outcome did not release next delivery")
	}
	readDelivery(t, patchDelivery(h, newer.ID, start), 200)
}

func TestDeliveryReviewBlocksCleanupUntilResolved(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	d := makePendingDelivery(t, h)
	readDelivery(t, patchDelivery(h, d.ID, attemptPatch("publishing", 1, firstAttemptID)), 200)
	expectStatus(t, deleteProject(h, projectID), 202)
	readDelivery(t, patchDelivery(h, d.ID, attemptPatch("review", 1, firstAttemptID)), 200)
	if len(listDeletions(t, h)) != 0 {
		t.Fatal("cleanup started before resolving delivery")
	}
	expectStatus(t, confirmStep(h, projectID, "gitops"), 409)
	readDelivery(t, patchDelivery(h, d.ID, attemptPatch("superseded", 1, firstAttemptID)), 200)
	if len(listDeletions(t, h)) != 1 {
		t.Fatal("review resolution did not release cleanup")
	}
}

func TestConcurrentDeliveryStartsAndOutcomesAfterHeadChange(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	a, b := createTwoDeliveries(t, h)

	// Give both deliveries the same timestamps to exercise the ID tie-breaker.
	deliverySQL(t, db, "UPDATE deliveries SET next_attempt_at = '2000-01-01', created_at = '2000-01-01'")
	ordered := listScheduler(t, h)
	ids := []string{a.ID, b.ID}
	slices.Sort(ids)
	if len(ordered) != 2 || ordered[0].ID != ids[0] || ordered[1].ID != ids[1] {
		t.Fatalf("unexpected GET order: %+v", ordered)
	}
	expectStatus(t, patchDelivery(h, "ac834b0c-b2b2-4a7d-8fe8-43fd97018e18", attemptPatch("publishing", 1, firstAttemptID)), 404)

	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, d := range []deliveryResponse{a, b} {
		go func() {
			<-start
			results <- patchDelivery(h, d.ID, attemptPatch("publishing", 1, firstAttemptID))
		}()
	}
	close(start)
	var winner deliveryResponse
	conflicts := 0
	for range 2 {
		resp := <-results
		if resp.Code == 409 {
			conflicts++
			continue
		}
		winner = readDelivery(t, resp, 200)
	}
	if conflicts != 1 || winner.Attempts != 1 || winner.Status != "publishing" {
		t.Fatalf("expected one publishing delivery: %+v, conflicts=%d", winner, conflicts)
	}
	var rejected deliveryResponse
	for _, d := range []deliveryResponse{a, b} {
		if winner.ID != d.ID {
			rejected = d
		}
	}

	expectStatus(t, postObservation(h, winner.ProjectID, shaA, 1, shaB), 200)
	recovered := listScheduler(t, testHandler(db))
	if len(recovered) != 2 || recovered[0].ID != winner.ID || recovered[0].IsCurrent ||
		recovered[0].Status != "publishing" || recovered[1].Attempts != 0 {
		t.Fatalf("HEAD change hid or changed a publishing delivery: %+v", recovered)
	}
	readDelivery(t, patchDelivery(h, winner.ID, attemptPatch("publishing", 1, firstAttemptID)), 200)
	success := attemptPatch("published", 1, firstAttemptID)
	published := readDelivery(t, patchDelivery(h, winner.ID, success), 200)
	if published.Status != "published" || published.IsCurrent || published.PublishedAt == nil {
		t.Fatalf("lost completed publication after HEAD change: %+v", published)
	}
	expectStatus(t, postObservation(h, winner.ProjectID, shaB, 2, shaC), 200)
	replay := readDelivery(t, patchDelivery(h, winner.ID, success), 200)
	if replay.Status != "published" || replay.PublishedAt == nil || !replay.PublishedAt.Equal(*published.PublishedAt) ||
		!replay.UpdatedAt.Equal(published.UpdatedAt) {
		t.Fatalf("publication history changed: %+v", replay)
	}

	readDelivery(t, patchDelivery(h, rejected.ID, attemptPatch("publishing", 1, firstAttemptID)), 200)
	expectStatus(t, postObservation(h, rejected.ProjectID, shaA, 1, shaB), 200)
	failure := fmt.Sprintf(`{"status":"pending","attempt":1,"attempt_id":%q,
		"last_error":"publishing failed","next_attempt_at":"2099-11-29T12:05:00Z"}`, firstAttemptID)
	guarded := fmt.Sprintf(`{"status":"pending","attempt":1,"attempt_id":%q,"require_current":true,
		"last_error":"publishing failed","next_attempt_at":"2099-11-29T12:05:00Z"}`, firstAttemptID)
	expectStatus(t, patchDelivery(h, rejected.ID, guarded), 409)
	if got := soleDelivery(t, h); got.ID != rejected.ID || got.Status != "publishing" || got.IsCurrent {
		t.Fatalf("guarded retry did not preserve the ambiguous publication: %+v", got)
	}
	for range 2 {
		superseded := readDelivery(t, patchDelivery(h, rejected.ID, failure), 200)
		if superseded.Status != "superseded" || superseded.Attempts != 1 || superseded.LastError == nil ||
			*superseded.LastError != "publishing failed" {
			t.Fatalf("stale failed attempt was retried or lost: %+v", superseded)
		}
	}
	readDelivery(t, patchDelivery(h, rejected.ID, attemptPatch("superseded", 1, firstAttemptID)), 200)
	if got := listScheduler(t, h); len(got) != 0 {
		t.Fatalf("finished deliveries remained eligible: %+v", got)
	}
}

func TestDeliveryStartRacesObservation(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	expectStatus(t, succeedBuild(h, b.ID), 200)
	d := soleDelivery(t, h)

	start := make(chan struct{})
	observation, claim := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		observation <- postObservation(h, projectID, shaA, 1, shaB)
	}()
	go func() {
		<-start
		claim <- patchDelivery(h, d.ID, attemptPatch("publishing", 1, firstAttemptID))
	}()
	close(start)
	expectStatus(t, <-observation, 200)
	outcome := readDelivery(t, <-claim, 200)
	switch outcome.Status {
	case "publishing":
		stale := soleDelivery(t, h)
		if stale.IsCurrent || stale.Attempts != 1 {
			t.Fatalf("unexpected publishing state after HEAD change: %+v", stale)
		}
		superseded := readDelivery(t, patchDelivery(h, d.ID, attemptPatch("superseded", 1, firstAttemptID)), 200)
		if superseded.Status != "superseded" {
			t.Fatalf("unexpected cancellation: %+v", superseded)
		}
	case "superseded":
		if outcome.Attempts != 0 || outcome.IsCurrent {
			t.Fatalf("obsolete delivery started: %+v", outcome)
		}
	default:
		t.Fatalf("unexpected reservation outcome: %+v", outcome)
	}
	if len(listScheduler(t, h)) != 0 {
		t.Fatal("obsolete delivery is still scheduled")
	}
}

func succeedBuild(h http.Handler, id string) *httptest.ResponseRecorder {
	return request(h, "PATCH", buildsPath+"/"+id, ciTestToken, fmt.Sprintf(
		`{"pipeline_runs":{"frontend":"front-run"},"image_digests":{"frontend":%q},
		  "pipeline_run_cleanup":{"frontend":true},"status":"succeeded"}`, frontImage))
}

func createTwoDeliveries(t *testing.T, h http.Handler) (deliveryResponse, deliveryResponse) {
	t.Helper()
	for _, id := range []string{projectID, disabledID} {
		expectStatus(t, postProject(h, id, repoURL, true), 201)
		expectStatus(t, postObservation(h, id, "", 0, shaA), 200)
		b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
		expectStatus(t, succeedBuild(h, b.ID), 200)
	}
	deliveries := listScheduler(t, h)
	if len(deliveries) != 2 {
		t.Fatalf("expected two deliveries, got %+v", deliveries)
	}
	return deliveries[0], deliveries[1]
}

func listScheduler(t *testing.T, h http.Handler) []deliveryResponse {
	t.Helper()
	resp := request(h, "GET", deliveriesPath, schedulerTestToken, "")
	expectStatus(t, resp, 200)
	var result []deliveryResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || result == nil {
		t.Fatalf("expected an array of deliveries: %s (%v)", resp.Body, err)
	}
	return result
}

func soleDelivery(t *testing.T, h http.Handler) deliveryResponse {
	t.Helper()
	items := listScheduler(t, h)
	if len(items) != 1 {
		t.Fatalf("expected one delivery, got %+v", items)
	}
	return items[0]
}

func patchDelivery(h http.Handler, id, body string) *httptest.ResponseRecorder {
	return request(h, "PATCH", deliveriesPath+"/"+id, schedulerTestToken, body)
}

func readDelivery(t *testing.T, resp *httptest.ResponseRecorder, status int) deliveryResponse {
	t.Helper()
	expectStatus(t, resp, status)
	var result deliveryResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func attemptPatch(status string, attempt int, attemptID string) string {
	return fmt.Sprintf(`{"status":%q,"attempt":%d,"attempt_id":%q}`, status, attempt, attemptID)
}

func deliverySQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}
