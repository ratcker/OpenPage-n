package tests

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

type disconnected struct{ *httptest.ResponseRecorder }

func (disconnected) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestRestartAfterCommittedRequestWithoutResponse(t *testing.T) {
	db, h := observedProject(t)
	logs := captureRequests(t)
	send := func(method, path, token, body string) map[string]any {
		t.Helper()
		logs.Reset()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Request-ID", nextAttemptID)
		// Запрос доходит до COMMIT, но записать подтверждение клиенту уже нельзя.
		resp := disconnected{httptest.NewRecorder()}
		h.ServeHTTP(resp, req)
		expectStatus(t, resp.ResponseRecorder, 200)
		var entry map[string]any
		if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["request_id"] != nextAttemptID || entry["project_id"] != projectID ||
			entry["response_failed"] != true || entry["level"] != "WARN" || entry["attempt"] != float64(1) {
			t.Fatalf("missing request context: %v", entry)
		}
		h = testHandler(db)
		return entry
	}

	claim := send("POST", claimPath, ciTestToken, "")
	b := readClaim(t, request(h, "GET", buildsPath+"/running", ciTestToken, ""))
	if claim["build_id"] != b.ID {
		t.Fatalf("lost running build: %v", claim)
	}
	expectStatus(t, request(h, "POST", claimPath, ciTestToken, ""), 204)
	expectStatus(t, succeedBuild(h, b.ID), 200)
	d := soleDelivery(t, h)
	path := deliveriesPath + "/" + d.ID
	for _, status := range []string{"publishing", "published"} {
		body := attemptPatch(status, 1, firstAttemptID)
		entry := send("PATCH", path, schedulerTestToken, body)
		if entry["build_id"] != b.ID || entry["delivery_id"] != d.ID || entry["attempt_id"] != firstAttemptID ||
			entry["delivery_status"] != status {
			t.Fatalf("lost delivery context: %v", entry)
		}
		replayed := readDelivery(t, patchDelivery(h, d.ID, body), 200)
		if replayed.Status != status || replayed.Attempts != 1 || *replayed.AttemptID != firstAttemptID {
			t.Fatalf("unexpected delivery replay: %v", replayed)
		}
	}
	if len(listScheduler(t, h)) != 0 {
		t.Fatal("published delivery reappeared in queue")
	}
	assertBuildCounts(t, db, map[string]int{"succeeded": 1})
}
