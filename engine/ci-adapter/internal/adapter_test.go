package ciadapter

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestKubeErrorOmitsResponse(t *testing.T) {
	err := kubeError("create", apierrors.NewBadRequest("private-value"))
	if !strings.Contains(err.Error(), "HTTP 400") || strings.Contains(err.Error(), "private-value") {
		t.Error("expected HTTP status without Kubernetes response body")
	}
}

func TestReconcileAcrossRestarts(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "успешная сборка"
		if fail {
			name = "ошибка сборки api"
		}
		t.Run(name, func(t *testing.T) { testBuildRecovery(t, fail) })
	}
}

func testBuildRecovery(t *testing.T, fail bool) {
	t.Helper()
	b := sampleBuild()
	b.Config.Services = map[string]serviceConfig{
		"worker": b.Config.Services["backend"],
		"api":    b.Config.Services["frontend"],
	}
	var stateMu sync.Mutex
	claimed, lostRegistrationResponse, lostOutcomeResponse, lostCleanupResponse := false, false, false, false
	created := []string{}
	runs := map[string]*unstructured.Unstructured{}
	pendingPVC := ""
	const runsPath = "/apis/tekton.dev/v1/namespaces/openpage-ci/pipelineruns"
	const pvcPath = "/api/v1/namespaces/openpage-ci/persistentvolumeclaims"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stateMu.Lock()
		defer stateMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		reply := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		switch {
		case r.Method == http.MethodGet && r.URL.Path == buildsPath+"/running":
			if !claimed || b.Status != "running" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			reply(b)
		case r.Method == http.MethodPost && r.URL.Path == buildsPath+"/claim":
			if claimed {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			claimed = true
			reply(b)
		case r.Method == http.MethodPatch && r.URL.Path == buildsPath+"/"+b.ID:
			var input buildPatch
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for service, name := range input.PipelineRuns {
				b.PipelineRuns[service] = name
				b.Cleanup[service] = false
			}
			for service, digest := range input.ImageDigests {
				b.ImageDigests[service] = digest
			}
			if input.FailedService != "" {
				b.FailedService = input.FailedService
			}
			for service := range input.Cleanup {
				name := b.PipelineRuns[service]
				if pendingPVC == name || runs[name] != nil {
					t.Errorf("confirmed cleanup with resources still present for %s", service)
				}
				b.Cleanup[service] = true
			}
			if input.Status != "" {
				for service := range b.PipelineRuns {
					if !b.Cleanup[service] {
						t.Errorf("finished before cleanup of %s", service)
					}
				}
				b.Status = input.Status
			}
			if !lostRegistrationResponse && len(input.PipelineRuns) > 0 {
				lostRegistrationResponse = true
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if !lostOutcomeResponse && (input.FailedService != "" || len(input.ImageDigests) > 0) {
				lostOutcomeResponse = true
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if fail && !lostCleanupResponse && len(input.Cleanup) > 0 {
				lostCleanupResponse = true
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			reply(b.buildState)
		case r.Method == http.MethodPost && r.URL.Path == runsPath:
			run := new(unstructured.Unstructured)
			if err := json.NewDecoder(r.Body).Decode(run); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			service := run.GetLabels()["openpage.rf/service"]
			name := run.GetName()
			if b.PipelineRuns[service] != name || (service == "worker" && !b.Cleanup["api"]) {
				t.Errorf("created %s before registration or prior service cleanup", service)
			}
			created = append(created, service)
			runs[name] = run
			run.SetUID("test-uid")
			applyTektonDefaults(run)
			digest := "sha256:" + strings.Repeat("a", 64)
			status := "True"
			if service == "api" {
				status = "Unknown"
			}
			run.Object["status"] = map[string]any{
				"conditions": []any{map[string]any{"type": "Succeeded", "status": status}},
				"results": []any{
					map[string]any{"name": "image-digest", "value": digest},
					map[string]any{"name": "image-reference", "value": imageRepository(b.ProjectID, service) + "@" + digest},
				},
			}
			// Имитируем создание запуска прямо перед повторным POST.
			w.WriteHeader(http.StatusConflict)
			reply(metav1.Status{Status: "Failure", Code: 409, Reason: metav1.StatusReasonAlreadyExists})
		case strings.HasPrefix(r.URL.Path, runsPath+"/"):
			name := strings.TrimPrefix(r.URL.Path, runsPath+"/")
			run := runs[name]
			if run == nil {
				w.WriteHeader(http.StatusNotFound)
				reply(metav1.Status{Status: "Failure", Code: 404, Reason: metav1.StatusReasonNotFound})
				return
			}
			if r.Method == http.MethodDelete {
				service := run.GetLabels()["openpage.rf/service"]
				if b.ImageDigests[service] == "" && b.FailedService != service {
					t.Error("deleted before saving the outcome")
				}
				var options metav1.DeleteOptions
				if err := json.NewDecoder(r.Body).Decode(&options); err != nil ||
					options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationForeground ||
					options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != run.GetUID() {
					t.Error("expected foreground deletion with a UID precondition")
				}
				delete(runs, name)
				pendingPVC = name
				reply(metav1.Status{Status: "Success"})
				return
			}
			reply(run)
		case r.Method == http.MethodGet && r.URL.Path == pvcPath:
			list := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaimList"}}
			if pendingPVC != "" {
				pvc := unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim"}}
				pvc.SetName("shared-pvc")
				pvc.SetOwnerReferences([]metav1.OwnerReference{
					{APIVersion: tektonVersion, Kind: "PipelineRun", Name: pendingPVC, UID: "test-uid"},
				})
				list.Items = append(list.Items, pvc)
				pendingPVC = ""
			}
			reply(list)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	var logs strings.Builder
	for i := 0; i < 12; i++ {
		// На каждом шаге новый адаптер восстанавливает состояние из API.
		engine, err := newEngineClient(server.URL, "test-token", time.Second)
		if err != nil {
			t.Fatal(err)
		}
		kube, err := dynamic.NewForConfig(&rest.Config{Host: server.URL, Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		a := adapter{engine: engine, runs: kube.Resource(pipelineRuns).Namespace(namespace), pvcs: kube.Resource(volumeClaims).Namespace(namespace), logger: slog.New(slog.NewTextHandler(&logs, nil))}
		err = a.reconcile(context.Background())
		switch {
		case i == 0:
			if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
				t.Fatalf("expected lost registration response, got %v", err)
			}
			stateMu.Lock()
			if len(runs) != 0 || b.PipelineRuns["api"] == "" {
				t.Error("creation must wait for confirmation of registration")
			}
			stateMu.Unlock()
		case i == 1:
			if err != nil {
				t.Fatal(err)
			}
			stateMu.Lock()
			run := runs[b.PipelineRuns["api"]]
			if len(created) != 1 || run == nil || b.ImageDigests["api"] != "" || b.FailedService != "" {
				stateMu.Unlock()
				t.Fatal("expected one running PipelineRun with no saved outcome")
			}
			status := "True"
			if fail {
				status = "False"
			}
			_ = unstructured.SetNestedSlice(run.Object, []any{map[string]any{"type": "Succeeded", "status": status}},
				"status", "conditions")
			stateMu.Unlock()
		case i == 2:
			if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
				t.Fatalf("expected lost outcome response, got %v", err)
			}
			stateMu.Lock()
			if len(runs) != 1 || b.Status != "running" {
				t.Error("temporary HTTP failure should pause without deletion or terminal status")
			}
			stateMu.Unlock()
		case fail && i == 5:
			if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
				t.Fatalf("expected lost cleanup response, got %v", err)
			}
			stateMu.Lock()
			if !b.Cleanup["api"] || b.Status != "running" {
				t.Error("cleanup was saved before the terminal status")
			}
			stateMu.Unlock()
		default:
			if err != nil {
				t.Fatal(err)
			}
		}
		stateMu.Lock()
		finished := b.Status != "running"
		stateMu.Unlock()
		if finished {
			break
		}
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	wantStatus, wantServices := "succeeded", []string{"api", "worker"}
	if fail {
		wantStatus, wantServices = "failed", []string{"api"}
	}
	out := logs.String()
	if strings.Count(out, "status="+wantStatus) != 1 || !strings.Contains(out, "build_id="+b.ID) ||
		!strings.Contains(out, "request_id=") || !strings.Contains(out, "attempt=1") ||
		!strings.Contains(out, "project_id="+b.ProjectID) || strings.Contains(out, b.RepoURL) {
		t.Error("expected one terminal log entry with build and project IDs and no repository URL")
	}
	if b.Status != wantStatus || !reflect.DeepEqual(created, wantServices) || len(runs) != 0 || pendingPVC != "" {
		t.Fatalf("status = %s, created = %v, remaining = %d, PVC = %q", b.Status, created, len(runs), pendingPVC)
	}
}
