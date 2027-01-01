package deployscheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

type fakeGitOps struct {
	writes, reads int
	published     []generator.Manifest
	writeErr      error
	checkErr      error
	acceptWrite   bool
	interrupt     context.CancelFunc
}

func (g *fakeGitOps) Write(_ context.Context, _ string, manifests []generator.Manifest) error {
	g.writes++
	if g.writeErr == nil || g.acceptWrite {
		g.published = manifests
	}
	if g.interrupt != nil {
		g.interrupt()
		return context.Canceled
	}
	return g.writeErr
}

func (g *fakeGitOps) MatchesRemote(_ context.Context, _ string, manifests []generator.Manifest) (bool, error) {
	g.reads++
	return reflect.DeepEqual(g.published, manifests), g.checkErr
}

type testAPIs struct {
	mu             sync.Mutex
	queue          []delivery
	deferred       map[string]deliveryPatch
	patches        []deliveryPatch
	authCalls      int
	requestIDs     []string
	auth           func(w http.ResponseWriter, d delivery)
	lostStart      bool
	lostFinish     bool
	staleAtRefresh bool
}

func newTestScheduler(t *testing.T, a *testAPIs, g *fakeGitOps) scheduler {
	t.Helper()
	a.deferred = map[string]deliveryPatch{}
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.requestIDs = append(a.requestIDs, r.Header.Get("X-Request-ID"))
		if r.Header.Get("Authorization") != "Bearer engine-token" {
			t.Error("missing Engine bearer token")
		}
		if r.Method == "GET" && r.URL.Path == deliveriesPath {
			items := []delivery{}
			for _, d := range a.queue {
				if d.Status == "publishing" || (d.Status == "pending" && a.deferred[d.ID].Status == "") {
					items = append(items, d)
				}
			}
			_ = json.NewEncoder(w).Encode(items)
			return
		}
		if r.Method != "PATCH" || !strings.HasPrefix(r.URL.Path, deliveriesPath+"/") {
			t.Errorf("unexpected Engine request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		index := -1
		for i, d := range a.queue {
			if r.URL.Path == deliveriesPath+"/"+d.ID {
				index = i
			}
		}
		if index < 0 {
			t.Error("unknown delivery")
			w.WriteHeader(404)
			return
		}
		var patch deliveryPatch
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&patch) != nil {
			t.Error("invalid PATCH request")
			w.WriteHeader(400)
			return
		}
		a.patches = append(a.patches, patch)
		d := &a.queue[index]
		if patch.Status == "publishing" && d.Status == "pending" {
			if patch.Attempt != d.Attempts+1 || !validate.UUID(patch.AttemptID) ||
				patch.AttemptID == d.AttemptID {
				t.Error("unexpected new attempt")
			}
			d.Status, d.AttemptID, d.Attempts = "publishing", patch.AttemptID, patch.Attempt
			if a.lostStart {
				a.lostStart = false
				w.WriteHeader(503)
				return
			}
		} else {
			if d.Status != "publishing" || patch.Attempt != d.Attempts || patch.AttemptID != d.AttemptID {
				t.Error("request used an incorrect active attempt")
				w.WriteHeader(409)
				return
			}
			if patch.Status == "publishing" && a.staleAtRefresh {
				d.IsCurrent = false
			}
			if patch.Status == "published" && a.lostFinish {
				a.lostFinish = false
				w.WriteHeader(503)
				return
			}
			if patch.Status == "pending" {
				if patch.NextAttemptAt == nil || time.Until(*patch.NextAttemptAt) > time.Minute ||
					time.Until(*patch.NextAttemptAt) < 55*time.Second {
					t.Error("incorrect retry interval")
				}
				if patch.RequireCurrent && !d.IsCurrent {
					w.WriteHeader(409)
					return
				}
				a.deferred[d.ID] = patch
			}
			d.Status = patch.Status
		}
		_ = json.NewEncoder(w).Encode(d)
	}))
	django := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.requestIDs = append(a.requestIDs, r.Header.Get("X-Request-ID"))
		a.authCalls++
		if r.Method != "POST" || r.URL.Path != authorizePath ||
			r.Header.Get("Authorization") != "Bearer django-token" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected Django request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		var data map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil || len(data) != 3 {
			t.Errorf("invalid Django authorization body: %v", err)
		}
		for _, d := range a.queue {
			if string(data["project_id"]) == fmt.Sprintf("%q", d.ProjectID) &&
				string(data["source_sha"]) == fmt.Sprintf("%q", d.SHA) &&
				string(data["config_revision"]) == fmt.Sprint(d.ConfigRevision) {
				if a.auth != nil {
					a.auth(w, d)
				} else {
					_, _ = io.WriteString(w, `{"allowed":true}`)
				}
				return
			}
		}
		t.Error("Django authorization used unexpected revision")
		w.WriteHeader(400)
	}))
	t.Cleanup(engine.Close)
	t.Cleanup(django.Close)
	newClient := func(url, token string) *apiClient {
		c, err := newAPIClient(url, token, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	return scheduler{engine: newClient(engine.URL, "engine-token"), django: newClient(django.URL, "django-token"),
		writer: g, chart: testChart, stateDir: t.TempDir(), renderTimeout: 10 * time.Second, gitTimeout: time.Second,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestDjangoDeferralAndNextProject(t *testing.T) {
	requireHelm(t)
	for _, unavailable := range []bool{false, true} {
		t.Run(fmt.Sprintf("unavailable=%t", unavailable), func(t *testing.T) {
			one, two := sampleDelivery(t), sampleDelivery(t)
			two.ID, two.ProjectID = "103338e4-381c-4f0e-9bc2-3b5cb8037003", "eeb3f452-c6d7-4631-a9f4-fe4b1d4438b6"
			setServiceIDs(two)
			a := &testAPIs{queue: []delivery{one, two}, auth: func(w http.ResponseWriter, d delivery) {
				if d.ID == one.ID && d.Attempts == 1 {
					if unavailable {
						w.WriteHeader(503)
					} else {
						_, _ = io.WriteString(w, `{"allowed":false}`)
					}
					return
				}
				_, _ = io.WriteString(w, `{"allowed":true}`)
			}}
			g := new(fakeGitOps)
			s := newTestScheduler(t, a, g)
			step(t, s)
			a.mu.Lock()
			pending := a.deferred[one.ID]
			a.mu.Unlock()
			reason := "Django не разрешил развёртывание"
			if unavailable {
				reason = "не удалось проверить разрешение на развёртывание в Django"
			}
			if pending.Status != "pending" || pending.Attempt != 1 || pending.LastError != reason || g.writes != 0 {
				t.Fatalf("ожидалась отложенная доставка с причиной %q, получена %q", reason, pending.LastError)
			}
			step(t, s)
			a.mu.Lock()
			b := a.queue[1]
			delete(a.deferred, one.ID) // Имитируем наступление next_attempt_at в Engine.
			a.mu.Unlock()
			if b.Status != "published" || g.writes != 1 {
				t.Fatal("other project did not publish")
			}
			step(t, s)
			a.mu.Lock()
			got := a.queue[0]
			a.mu.Unlock()
			if got.Status != "published" || got.Attempts != 2 || got.AttemptID == pending.AttemptID || g.writes != 2 {
				t.Fatal("deferred delivery did not start a separate second attempt")
			}
		})
	}
}

func TestSchedulerRecoversLostHTTPResponses(t *testing.T) {
	requireHelm(t)
	d := sampleDelivery(t)
	d.Config.PostgreSQL.Enabled = true
	a := &testAPIs{queue: []delivery{d}, lostStart: true, lostFinish: true, auth: func(w http.ResponseWriter, _ delivery) {
		_, _ = fmt.Fprintf(w, `{"allowed":true,"postgresql":{"host":"postgresql","port":5432,"database":"app","user":"app","encrypted_password":%q}}`, ciphertext())
	}}
	g := new(fakeGitOps)
	s := newTestScheduler(t, a, g)
	var logs strings.Builder
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	if err := s.reconcile(ctx); err == nil || g.writes != 0 {
		t.Fatal("ambiguous reservation must pause before writing")
	}
	if err := s.reconcile(ctx); err == nil || g.writes != 1 || g.published == nil {
		t.Fatalf("expected GitOps success and ambiguous Engine response: %v", err)
	}
	if strings.Contains(logs.String(), "status=published") {
		t.Error("logged publication before Engine confirmed it")
	}
	a.mu.Lock()
	a.queue[0].IsCurrent = false
	id, previousAuth := a.queue[0].AttemptID, a.authCalls
	a.mu.Unlock()
	// После перезапуска недоступны и чарт, и Django. Сохранённых манифестов
	// должно хватить для подтверждения той же попытки.
	s = scheduler{engine: s.engine, writer: g, stateDir: s.stateDir, logger: s.logger, gitTimeout: time.Second}
	step(t, s)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.queue[0].Status != "published" || a.queue[0].AttemptID != id || a.queue[0].Attempts != 1 ||
		a.authCalls != previousAuth || g.writes != 1 || g.reads != 2 {
		t.Fatal("did not recover exactly the previous publication")
	}
	out := logs.String()
	if strings.Count(out, "status=published") != 1 || !strings.Contains(out, "delivery_id="+d.ID) ||
		!strings.Contains(out, "request_id=") || !strings.Contains(out, "build_id="+d.BuildID) ||
		!strings.Contains(out, "attempt_id="+id) || !strings.Contains(out, "saved_manifests=true") ||
		strings.Contains(out, ciphertext()) {
		t.Error("expected one publication log with the recovered attempt and no credentials")
	}
}

func TestInterruptedPublicationResumesSameAttempt(t *testing.T) {
	requireHelm(t)
	a := &testAPIs{queue: []delivery{sampleDelivery(t)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := &fakeGitOps{interrupt: cancel}
	s := newTestScheduler(t, a, g)
	// Удалённая ветка уже обновлена, но планировщик не успел подтвердить публикацию.
	if err := s.reconcile(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected interruption: %v", err)
	}
	a.mu.Lock()
	d := a.queue[0]
	ids := append([]string(nil), a.requestIDs...)
	a.mu.Unlock()
	if d.Status != "publishing" || d.Attempts != 1 || len(ids) < 4 {
		t.Fatal("interrupted publication lost its state")
	}
	for _, id := range ids {
		if len(id) != 32 || id != ids[0] {
			t.Fatal("Engine and Django requests must be correlated")
		}
	}
	g.interrupt = nil
	step(t, s)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.queue[0].Status != "published" || a.queue[0].AttemptID != d.AttemptID ||
		g.writes != 1 || g.reads != 1 || a.requestIDs[len(ids)] == ids[0] {
		t.Fatal("recovery must confirm the same attempt without another write")
	}
}

func TestRecoverReleaseWithoutIsolation(t *testing.T) {
	requireHelm(t)
	d := sampleDelivery(t)
	d.Status, d.Attempts, d.AttemptID = "publishing", 1, "843ecbb6-5aef-4b3a-9a73-04907be5b2d9"
	writer := new(fakeGitOps)
	s := newTestScheduler(t, &testAPIs{queue: []delivery{d}}, writer)
	if err := s.saveAttempt(d, []generator.Manifest{{Kind: "Deployment", Name: "backend"}}); err != nil {
		t.Fatal(err)
	}
	step(t, s)
	for _, m := range writer.published {
		if m.Kind == "NetworkPolicy" && m.Name == "project-internal" {
			return
		}
	}
	t.Fatal("при восстановлении выпуска не добавлена изоляция проекта")
}

func TestSchedulerDoesNotWriteStaleRelease(t *testing.T) {
	requireHelm(t)
	a := &testAPIs{queue: []delivery{sampleDelivery(t)}, staleAtRefresh: true}
	g := new(fakeGitOps)
	s := newTestScheduler(t, a, g)
	step(t, s)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.queue[0].Status != "superseded" || g.writes != 0 || g.reads != 1 {
		t.Fatal("stale delivery reached Write")
	}
}

func TestStaleMismatchReleasesNextProject(t *testing.T) {
	requireHelm(t)
	for _, exclusive := range []bool{false, true} {
		t.Run(fmt.Sprintf("exclusive=%t", exclusive), func(t *testing.T) {
			d, other := sampleDelivery(t), sampleDelivery(t)
			d.Status, d.Attempts, d.AttemptID, d.IsCurrent = "publishing", 1, "843ecbb6-5aef-4b3a-9a73-04907be5b2d9", false
			other.ID, other.ProjectID = "103338e4-381c-4f0e-9bc2-3b5cb8037003", "eeb3f452-c6d7-4631-a9f4-fe4b1d4438b6"
			setServiceIDs(other)
			a := &testAPIs{queue: []delivery{d, other}}
			g := &fakeGitOps{checkErr: errors.New("remote timeout")}
			s := newTestScheduler(t, a, g)
			s.exclusiveProjectPaths = exclusive
			manifests, err := s.render(context.Background(), d, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.saveAttempt(d, manifests); err != nil {
				t.Fatal(err)
			}
			if err := s.reconcile(context.Background()); err == nil {
				t.Fatal("ignored remote check failure")
			}
			g.checkErr = nil
			step(t, s)
			a.mu.Lock()
			got, calls := a.queue[0], a.authCalls
			a.mu.Unlock()
			want := "review"
			if exclusive {
				want = "superseded"
			}
			if got.Status != want || got.AttemptID != d.AttemptID || got.Attempts != 1 || g.writes != 0 || calls != 0 {
				t.Fatalf("incorrect stale recovery: %+v", got)
			}
			step(t, s)
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.queue[1].Status != "published" || g.writes != 1 || a.authCalls != 1 {
				t.Fatal("stale delivery blocked the next project")
			}
			if !exclusive {
				data, err := os.ReadFile(filepath.Join(s.stateDir, "review-"+d.ID+"-"+d.AttemptID+".json"))
				var archived savedAttempt
				if err != nil || json.Unmarshal(data, &archived) != nil || archived.DeliveryID != d.ID ||
					archived.AttemptID != d.AttemptID || archived.Attempt != 1 || !reflect.DeepEqual(archived.Manifests, manifests) {
					t.Fatalf("lost evidence for manual review: %v", err)
				}
			}
		})
	}
}

func TestSchedulerChecksAmbiguousGitWrite(t *testing.T) {
	requireHelm(t)
	for _, accepted := range []bool{true, false} {
		t.Run(fmt.Sprintf("accepted=%t", accepted), func(t *testing.T) {
			a := &testAPIs{queue: []delivery{sampleDelivery(t)}}
			g := &fakeGitOps{writeErr: errors.New("push response lost"), acceptWrite: accepted}
			s := newTestScheduler(t, a, g)
			step(t, s)
			a.mu.Lock()
			defer a.mu.Unlock()
			want := "published"
			if !accepted {
				want = "pending"
				if !a.deferred[a.queue[0].ID].RequireCurrent {
					t.Fatal("retry did not guard against stale ambiguous outcome")
				}
			}
			if a.queue[0].Status != want || g.writes != 1 || g.reads != 1 {
				t.Fatal("ambiguous Git write was not reconciled")
			}
		})
	}
}

func TestDjangoInvalidResponseAndRedirect(t *testing.T) {
	for _, body := range []string{`{}`, `{"allowed":null}`, `{"allowed":true} {}`, `{"allowed":true,"password":"ignored"}`, "redirect"} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != authorizePath {
					t.Error("authorization followed a redirect")
				}
				if body == "redirect" {
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					return
				}
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			c, err := newAPIClient(server.URL, "token", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.authorize(context.Background(), sampleDelivery(t)); err == nil {
				t.Fatal("accepted incorrect authorization response")
			}
		})
	}
}

func step(t *testing.T, s scheduler) {
	t.Helper()
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStateDoesNotAcceptTruncatedJSON(t *testing.T) {
	dir := t.TempDir()
	if err := saveState(dir, "test.json", struct{}{}); err != nil {
		t.Fatal(err)
	}
	// После двух байтов JSON уже корректен, но перевод строки тоже входит в лимит.
	var dst struct{}
	if err := readState(dir, "test.json", 2, &dst); err == nil {
		t.Fatal("accepted oversized state")
	}
	if err := readState(dir, "test.json", 3, &dst); err != nil {
		t.Fatal(err)
	}
}
