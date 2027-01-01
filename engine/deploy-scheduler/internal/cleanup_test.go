package deployscheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"
)

const (
	cleanupID = "0812951a-c377-4045-8c09-83595bd5222d"
	secondID  = "7ad4d2ed-e588-4809-b686-61b9b5e4275a"
)

type stepFunc func(context.Context, string, string) (bool, error)

func (f stepFunc) runStep(ctx context.Context, d projectDeletion, step string) (bool, error) {
	return f(ctx, d.ID, step)
}

func TestCleanupContinuesOtherProjectsAndResumesFromEngine(t *testing.T) {
	var mu sync.Mutex
	steps := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "POST" && r.URL.Path == reconcilePath && r.Header.Get("Authorization") == "Bearer django-token" {
			_, _ = fmt.Fprint(w, `{"ok":true}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer engine-token" {
			t.Error("missing Engine token")
		}
		switch {
		case r.Method == "GET" && r.URL.Path == deletionsPath:
			items := []projectDeletion{{cleanupID, "deleting", true, []string{"gitops", "argocd"}, []string{"worker"}}}
			if len(steps) < len(cleanupSteps) {
				items = append(items, projectDeletion{secondID, "deleting", true, steps, []string{"api"}})
			}
			_ = json.NewEncoder(w).Encode(items)
		case r.Method == "PATCH" && r.URL.Path == deletionsPath+"/"+secondID:
			var body map[string]string
			if len(steps) >= len(cleanupSteps) || json.NewDecoder(r.Body).Decode(&body) != nil || body["step"] != cleanupSteps[len(steps)] {
				t.Error("incorrect cleanup confirmation")
				w.WriteHeader(400)
				return
			}
			steps = append(steps, body["step"])
			if len(steps) == 1 {
				w.WriteHeader(503) // Engine сохранил результат, но ответ потерян.
				return
			}
			status, ready := "deleting", true
			if len(steps) == 4 {
				status, ready = "deleted", false
			}
			_ = json.NewEncoder(w).Encode(projectDeletion{secondID, status, ready, steps, []string{"api"}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	engine, err := newAPIClient(server.URL, "engine-token", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var performed []string
	django, _ := newAPIClient(server.URL, "django-token", time.Second)
	worker := stepFunc(func(_ context.Context, id, step string) (bool, error) {
		performed = append(performed, id+":"+step)
		return id == secondID, nil
	})
	dir := t.TempDir()
	for range 5 {
		s := scheduler{engine: engine, django: django, cleanup: worker, stateDir: dir, logger: slog.Default()}
		if err := s.reconcileDeletions(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		cleanupID + ":namespace", secondID + ":gitops", cleanupID + ":namespace", secondID + ":argocd",
		cleanupID + ":namespace", secondID + ":namespace", cleanupID + ":namespace", secondID + ":ghcr",
		cleanupID + ":namespace",
	}
	if !reflect.DeepEqual(performed, want) {
		t.Fatalf("cleanup calls = %v, want %v", performed, want)
	}
}

func TestReconcileAfterCleanupRetriesWithEmptyEngineQueue(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == deletionsPath && r.Header.Get("Authorization") == "Bearer engine-token":
			_, _ = fmt.Fprint(w, "[]")
		case r.Method == "POST" && r.URL.Path == reconcilePath && r.Header.Get("Authorization") == "Bearer django-token":
			calls++
			if calls == 1 {
				w.WriteHeader(503)
				return
			}
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	for attempt := 1; attempt <= 2; attempt++ {
		engine, _ := newAPIClient(server.URL, "engine-token", time.Second)
		django, _ := newAPIClient(server.URL, "django-token", time.Second)
		s := scheduler{engine: engine, django: django}
		if err := s.reconcileDeletions(context.Background()); (err != nil) != (attempt == 1) {
			t.Fatalf("unexpected reconciliation result on attempt %d: %v", attempt, err)
		}
	}
}

func TestCleanupValidatesEngineProgress(t *testing.T) {
	for _, response := range []string{
		`null`, `[{"id":"invalid","status":"deleting","ready":true,"services":["api"],"completed_steps":[]}]`,
		fmt.Sprintf(`[{"id":%q,"status":"deleting","ready":false,"services":["api"],"completed_steps":[]}]`, cleanupID),
		fmt.Sprintf(`[{"id":%q,"status":"deleting","ready":true,"services":["api"],"completed_steps":["argocd"]}]`, cleanupID),
		fmt.Sprintf(`[{"id":%q,"status":"deleted","ready":false,"services":["api"],"completed_steps":["gitops","argocd","namespace","ghcr"]}]`, cleanupID),
		fmt.Sprintf(`[{"id":%q,"status":"deleting","ready":true,"completed_steps":[]}]`, cleanupID),
	} {
		t.Run(response, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, response)
			}))
			defer server.Close()
			engine, _ := newAPIClient(server.URL, "engine-token", time.Second)
			if _, err := engine.deletions(context.Background()); err == nil {
				t.Fatal("accepted invalid deletion state")
			}
		})
	}
}

func TestPublicationPollRunsWhileCleanupIsBusy(t *testing.T) {
	polled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case deletionsPath:
			_ = json.NewEncoder(w).Encode([]projectDeletion{{cleanupID, "deleting", true, []string{}, []string{"api"}}})
		case deliveriesPath:
			_, _ = fmt.Fprint(w, "[]")
			select {
			case polled <- struct{}{}:
			default:
			}
		default:
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	engine, _ := newAPIClient(server.URL, "engine-token", time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := make(chan struct{})
	s := scheduler{engine: engine, logger: slog.Default(), cleanup: stepFunc(func(ctx context.Context, _, _ string) (bool, error) {
		close(started)
		<-ctx.Done()
		return false, ctx.Err()
	})}
	done := make(chan struct{})
	go func() { s.run(ctx, 10*time.Millisecond); close(done) }()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("cleanup did not start")
	}
	select {
	case <-polled:
	default:
	}
	select {
	case <-polled:
	case <-ctx.Done():
		t.Fatal("busy cleanup blocked publication")
	}
}

func TestSchedulerStateLock(t *testing.T) {
	dir := t.TempDir()
	first, err := lockScheduler(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockScheduler(dir); err == nil {
		second.Close()
		t.Fatal("two schedulers locked the same directory")
	}
	first.Close()
	restarted, err := lockScheduler(dir)
	if err != nil {
		t.Fatal(err)
	}
	restarted.Close()
}
