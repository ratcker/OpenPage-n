package tests

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

const historyPath = createPath + "/" + projectID + "/builds"

func observedProject(t *testing.T) (*sql.DB, http.Handler) {
	t.Helper()
	db, _ := testDB(t)
	h := testHandler(db)
	expectStatus(t, postProject(h, projectID, repoURL, true), 201)
	expectStatus(t, postObservation(h, projectID, "", 0, shaA), 200)
	return db, h
}

func failAttempt(t *testing.T, h http.Handler, id, event string) {
	t.Helper()
	path := buildsPath + "/" + id
	patch := func(body string) { expectStatus(t, request(h, "PATCH", path, ciTestToken, body), 200) }
	patch(`{"pipeline_runs":{"frontend":"run"}}`)
	data := fmt.Sprintf(`{"failed_service":"frontend","diagnostics":{"frontend":[{"stage":"build","reason":"Error","exit_code":1,"events":[%q]}]}}`, event)
	patch(data)
	patch(data)
	expectStatus(t, request(h, "PATCH", path, ciTestToken, `{"status":"failed"}`), 409)
	patch(`{"pipeline_run_cleanup":{"frontend":true}}`)
	patch(`{"status":"failed"}`)
	patch(`{"status":"failed"}`)
}

func TestAutomaticRetriesSurviveRestart(t *testing.T) {
	db, h := observedProject(t)
	var event, snapshot string
	for n := 1; n <= 3; n++ {
		b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
		if n == 1 {
			event = b.SourceEventID
			snapshot = string(b.ConfigSnapshot)
		}
		if b.SourceEventID != event || string(b.ConfigSnapshot) != snapshot || b.SHA != shaA || len(b.PipelineRuns) != 0 {
			t.Fatal("attempt lost identity or reused resource state")
		}
		failAttempt(t, h, b.ID, "Network timeout")
		h = testHandler(db)
		expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
		if n < 3 {
			var delay float64
			if err := db.QueryRow("SELECT extract(epoch from ready_at-created_at) FROM builds WHERE status='pending'").Scan(&delay); err != nil || delay < float64(30*n*n) || delay > float64(30*n*n)+3 {
				t.Fatalf("bad backoff %v %v", delay, err)
			}
			if _, err := db.Exec("UPDATE builds SET ready_at=now() WHERE status='pending'"); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertBuildCounts(t, db, map[string]int{"failed": 3})
	res := request(h, "GET", historyPath, platformTestToken, "")
	expectStatus(t, res, 200)
	var data struct {
		Builds []struct {
			Attempt     int
			Diagnostics map[string]json.RawMessage
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil || len(data.Builds) != 3 || data.Builds[0].Attempt != 3 || len(data.Builds[2].Diagnostics) == 0 || strings.Contains(res.Body.String(), "config_snapshot") {
		t.Fatal(res.Body.String())
	}
	if _, err := db.Exec("UPDATE builds SET updated_at=now()-interval '8 days'"); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
	var count int
	if err := db.QueryRow("SELECT count(*) FROM builds WHERE diagnostics<>'{}'").Scan(&count); err != nil || count != 0 {
		t.Fatal("log expiration", count, err)
	}
}

func TestRebuildSerializesAndUsesCurrentConfig(t *testing.T) {
	db, h := observedProject(t)
	first := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	failAttempt(t, h, first.ID, "CRITICAL vulnerability blocked")
	assertBuildCounts(t, db, map[string]int{"failed": 1})
	expectStatus(t, request(h, "GET", historyPath, ciTestToken, ""), 401)
	body := fmt.Sprintf(`{"observed_revision":1,"config_revision":1,"last_build_id":%q}`, first.ID)
	expectStatus(t, request(h, "POST", historyPath, watcherTestToken, body), 401)
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- request(h, "POST", historyPath, platformTestToken, body).Code }()
	}
	wg.Wait()
	close(codes)
	accepted := 0
	for code := range codes {
		if code == 202 {
			accepted++
		} else if code != 409 {
			t.Fatal(code)
		}
	}
	if accepted != 1 {
		t.Fatal("duplicate enqueue", accepted)
	}
	next := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	if next.ID == first.ID || next.SourceEventID != first.SourceEventID {
		t.Fatal("manual retry changed source")
	}
	failAttempt(t, h, next.ID, "Logs unavailable")
	assertBuildCounts(t, db, map[string]int{"failed": 2})
	expectStatus(t, request(h, "POST", historyPath, platformTestToken, body), 409)
	expectStatus(t, putConfig(h, projectID, 1, bothConfig), 200)
	body = fmt.Sprintf(`{"observed_revision":1,"config_revision":2,"last_build_id":%q}`, next.ID)
	expectStatus(t, request(h, "POST", historyPath, platformTestToken, body), 202)
	latest := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	if latest.SourceEventID != first.SourceEventID || latest.ConfigRevision != 2 || !strings.Contains(string(latest.ConfigSnapshot), "backend") {
		t.Fatalf("wrong snapshot: %s", latest.ID)
	}
}

func TestStaleRetryAndQueueFairness(t *testing.T) {
	for _, when := range []string{"before", "after", "config"} {
		t.Run(when, func(t *testing.T) {
			db, h := observedProject(t)
			b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
			if when == "before" {
				expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
			}
			failAttempt(t, h, b.ID, "Connection interrupted")
			if when == "after" {
				expectStatus(t, postObservation(h, projectID, shaA, 1, shaB), 200)
			}
			if when == "config" {
				expectStatus(t, putConfig(h, projectID, 1, bothConfig), 200)
			}
			if _, err := db.Exec("UPDATE builds SET ready_at=now() WHERE status='pending'"); err != nil {
				t.Fatal(err)
			}
			if when == "config" {
				expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
				return
			}
			current := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
			if current.SHA != shaB {
				t.Fatal("stale retry claimed")
			}
		})
	}
	_, h := observedProject(t)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	failAttempt(t, h, b.ID, "Network timeout")
	expectStatus(t, postProject(h, disabledID, repoURL, true), 201)
	expectStatus(t, postObservation(h, disabledID, "", 0, shaB), 200)
	if readClaim(t, request(h, "POST", claimPath, ciTestToken, "")).ProjectID != disabledID {
		t.Fatal("backoff blocked another project")
	}
}

func TestRejectRawLogs(t *testing.T) {
	_, h := observedProject(t)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	body := `{"failed_service":"frontend","diagnostics":{"frontend":[{"stage":"build","reason":"Error","events":["private=value"]}]}}`
	resp := request(h, "PATCH", buildsPath+"/"+b.ID, ciTestToken, body)
	expectStatus(t, resp, 400)
	if strings.Contains(resp.Body.String(), "private") {
		t.Fatal("logged raw input")
	}
}

func TestOnlySuccessfulRetryReachesScheduler(t *testing.T) {
	db, h := observedProject(t)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	failAttempt(t, h, b.ID, "Network timeout")
	if len(listScheduler(t, h)) != 0 {
		t.Fatal("failure created a delivery")
	}
	deliverySQL(t, db, "UPDATE builds SET ready_at=now() WHERE status='pending'")
	retry := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	expectStatus(t, succeedBuild(h, retry.ID), 200)
	expectStatus(t, succeedBuild(h, retry.ID), 200)
	d := soleDelivery(t, h)
	if !d.IsCurrent || d.BuildID != retry.ID || d.SHA != shaA || d.ObservedRevision != 1 || d.ConfigRevision != 1 {
		t.Fatal("delivery lost retry or revision identity")
	}
	state := request(h, "GET", createPath+"/"+projectID+"/state", platformTestToken, "")
	expectStatus(t, state, 200)
	var current struct {
		Status string `json:"build_status"`
	}
	if err := json.Unmarshal(state.Body.Bytes(), &current); err != nil || current.Status != "succeeded" {
		t.Fatal("project state does not show the latest attempt")
	}
	body := fmt.Sprintf(`{"observed_revision":1,"config_revision":1,"last_build_id":%q}`, retry.ID)
	expectStatus(t, request(h, "POST", historyPath, platformTestToken, body), 202)
	if len(listScheduler(t, h)) != 0 {
		t.Fatal("old pending delivery remained eligible")
	}
	expectStatus(t, patchDelivery(h, d.ID, attemptPatch("publishing", 1, firstAttemptID)), 409)
}

func TestBuildRejectsUnrecoverableCheckpoints(t *testing.T) {
	_, h := observedProject(t)
	b := readClaim(t, request(h, "POST", claimPath, ciTestToken, ""))
	path := buildsPath + "/" + b.ID
	patch := func(body string, status int) {
		t.Helper()
		expectStatus(t, request(h, "PATCH", path, ciTestToken, body), status)
	}
	patch(fmt.Sprintf(`{"image_digests":{"frontend":%q}}`, frontImage), 409)
	patch(`{"pipeline_runs":{"frontend":"front-run"}}`, 200)
	patch(`{"pipeline_run_cleanup":{"frontend":true}}`, 409)
	running := readClaim(t, request(h, "GET", buildsPath+"/running", ciTestToken, ""))
	if running.ID != b.ID || running.PipelineRunCleanup["frontend"] || len(running.ImageDigests) != 0 {
		t.Fatal("invalid checkpoint persisted")
	}
	expectStatus(t, succeedBuild(h, b.ID), 200)
}
