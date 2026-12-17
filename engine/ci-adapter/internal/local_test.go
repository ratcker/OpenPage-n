package ciadapter

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestLocalPodSpec(t *testing.T) {
	b := sampleBuild()
	b.localRegistry = "registry:5000"
	frontend := localBuildPod(&b, "frontend")
	spec := frontend.Object["spec"].(map[string]any)
	if frontend.GetNamespace() != namespace || frontend.GetName() != runName(b.ID, "frontend") ||
		spec["automountServiceAccountToken"] != false || spec["restartPolicy"] != "Never" {
		t.Fatalf("unexpected local Pod: %v", frontend.Object)
	}
	init := spec["initContainers"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(init["args"], []any{checkoutScript, "checkout", b.RepoURL, b.SHA, "web/Dockerfile", "web"}) {
		t.Fatalf("unexpected checkout parameters: %v", init["args"])
	}
	builder := spec["initContainers"].([]any)[1].(map[string]any)
	want := []any{
		"--context=dir:///openpage-source/repo/web",
		"--dockerfile=/openpage-source/repo/web/Dockerfile",
		"--destination=registry:5000/openpage/" + b.ProjectID + "-frontend:" + b.ID,
		"--insecure-registry=registry:5000", "--digest-file=/output/digest",
	}
	if !reflect.DeepEqual(builder["args"], want) {
		t.Fatalf("unexpected build arguments: %v", builder["args"])
	}

	scan := spec["containers"].([]any)[0].(map[string]any)
	if scan["name"] != "scan" || !strings.Contains(scan["args"].([]any)[0].(string), "--severity CRITICAL --exit-code 42") {
		t.Fatal("missing scan gate")
	}
	actual := frontend.DeepCopy()
	actual.SetUID("pod-uid")
	_ = unstructured.SetNestedField(actual.Object, "dev-node", "spec", "nodeName")
	if err := verifyRun(actual, frontend); err != nil {
		t.Fatal(err)
	}
	actual.Object["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["args"] = []any{"--destination=other"}
	if err := verifyRun(actual, frontend); err == nil {
		t.Fatal("accepted a Pod with mismatched build arguments")
	}
}

func TestLocalRegistry(t *testing.T) {
	if err := checkLocalRegistry("registry:5000"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"registry", "foo:0", "http://registry:5000", "user@registry:5000", "registry:5000/other", "registry:99999"} {
		if checkLocalRegistry(r) == nil {
			t.Errorf("accepted invalid registry %q", r)
		}
	}
	b := sampleBuild()
	b.PipelineRuns["frontend"] = runName(b.ID, "frontend")
	b.localRegistry = "registry:5000"
	b.ImageDigests["frontend"] = b.repository("frontend") + "@sha256:" + strings.Repeat("a", 64)
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
	b.localRegistry = ""
	if err := b.validate(); err == nil {
		t.Fatal("accepted a local digest during production reconciliation")
	}
}

func TestLocalPodReconcile(t *testing.T) {
	for _, outcome := range []string{"success", "failure", "missing digest"} {
		t.Run(outcome, func(t *testing.T) {
			b := sampleBuild()
			delete(b.Config.Services, "backend")
			const podPath = "/api/v1/namespaces/openpage-ci/pods"
			digest := "sha256:" + strings.Repeat("b", 64)
			var pod *unstructured.Unstructured
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				reply := func(value any) { _ = json.NewEncoder(w).Encode(value) }
				switch {
				case r.Method == http.MethodGet && r.URL.Path == buildsPath+"/running":
					reply(b)
				case r.Method == http.MethodPatch && r.URL.Path == buildsPath+"/"+b.ID:
					var input buildPatch
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
						t.Error(err)
					}
					if input.Diagnostics != nil {
						b.Diagnostics = input.Diagnostics
						raw, _ := json.Marshal(input.Diagnostics)
						if strings.Contains(string(raw), "never-record") {
							t.Error("raw secret sent to Engine")
						}
					}
					if input.PipelineRuns != nil {
						b.PipelineRuns = input.PipelineRuns
					}
					if input.ImageDigests != nil {
						b.ImageDigests = input.ImageDigests
					}
					if input.FailedService != "" {
						b.FailedService = input.FailedService
					}
					if input.Cleanup != nil {
						b.Cleanup = input.Cleanup
					}
					if input.Status != "" {
						b.Status = input.Status
					}
					reply(b.buildState)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/log"):
					if r.URL.Query().Get("limitBytes") != "32768" || r.URL.Query().Get("tailLines") != "120" {
						t.Error("unbounded logs")
					}
					_, _ = w.Write([]byte("connection reset by peer password=never-record\n"))
				case r.Method == http.MethodPost && r.URL.Path == podPath:
					if err := json.NewDecoder(r.Body).Decode(&pod); err != nil {
						t.Error(err)
						return
					}
					pod.SetUID("local-uid")
					pod.Object["status"] = map[string]any{"phase": "Running"}
					reply(pod)
				case r.URL.Path == podPath+"/"+runName(b.ID, "frontend") && r.Method == http.MethodGet:
					if pod == nil {
						w.WriteHeader(http.StatusNotFound)
						reply(metav1.Status{Status: "Failure", Code: 404, Reason: metav1.StatusReasonNotFound})
						return
					}
					phase, message := "Succeeded", digest+"\n"
					if outcome == "failure" {
						phase = "Failed"
					}
					if outcome == "missing digest" {
						message = ""
					}
					pod.Object["status"] = map[string]any{
						"phase": phase,
						"containerStatuses": []any{map[string]any{
							"name": "scan", "state": map[string]any{"terminated": map[string]any{"message": message}},
						}},
					}
					reply(pod)
				case r.URL.Path == podPath+"/"+runName(b.ID, "frontend") && r.Method == http.MethodDelete:
					if b.FailedService == "" && b.ImageDigests["frontend"] == "" {
						t.Error("attempted deletion before persisting the result")
					}
					if len(b.Diagnostics["frontend"]) == 0 {
						t.Error("deleted before saving diagnostics")
					}
					pod = nil
					reply(metav1.Status{Status: "Success"})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()

			for i := 0; i < 3; i++ {
				engine, err := newEngineClient(server.URL, "ci-token", time.Second)
				if err != nil {
					t.Fatal(err)
				}
				engine.localRegistry = "127.0.0.1:5000"
				kube, err := dynamic.NewForConfig(&rest.Config{Host: server.URL, Timeout: time.Second})
				if err != nil {
					t.Fatal(err)
				}
				logs, err := newDiagnostics(&rest.Config{Host: server.URL, Timeout: time.Second}, kube)
				if err != nil {
					t.Fatal(err)
				}
				a := adapter{engine: engine, diagnostics: logs, runs: kube.Resource(buildPods).Namespace(namespace),
					logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
				if err := a.reconcile(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			server.Close()
			if outcome == "failure" && b.Diagnostics["frontend"].Kind() != "transient" {
				t.Fatal("failed to recover network cause")
			}
			if outcome == "missing digest" && b.Diagnostics["frontend"].Kind() != "permanent" {
				t.Fatal("invalid digest retried")
			}
			if !b.Cleanup["frontend"] || pod != nil {
				t.Fatal("local workspace was not cleaned")
			}
			if outcome == "success" {
				if b.Status != "succeeded" || b.ImageDigests["frontend"] != "127.0.0.1:5000/openpage/"+b.ProjectID+"-frontend@"+digest {
					t.Fatalf("wrong local output: %+v", b.buildState)
				}
			} else if b.Status != "failed" || b.FailedService != "frontend" {
				t.Fatalf("wrong failure state: %+v", b.buildState)
			}
		})
	}
}

func TestPreUpgradePodCanOnlyBeCleaned(t *testing.T) {
	b := sampleBuild()
	b.localRegistry = "registry:5000"
	expected := localBuildPod(&b, "frontend")
	pod := expected.DeepCopy()
	pod.SetUID("legacy")
	spec := pod.Object["spec"].(map[string]any)
	init := spec["initContainers"].([]any)
	init[0].(map[string]any)["args"].([]any)[0] = checkoutSource + "test -f \"$3\" && test -d \"$4\"\n"
	builder := init[1].(map[string]any)
	builder["args"].([]any)[4] = "--digest-file=/dev/termination-log"
	builder["volumeMounts"] = builder["volumeMounts"].([]any)[:1]
	spec["initContainers"] = init[:1]
	spec["containers"] = []any{builder}
	pod.Object["status"] = map[string]any{"phase": "Succeeded", "containerStatuses": []any{map[string]any{"name": "build", "state": map[string]any{"terminated": map[string]any{"message": "sha256:" + strings.Repeat("a", 64)}}}}}
	if err := verifyRun(pod, expected); err != nil {
		t.Fatal(err)
	}
	if result, done := localPodResult(pod, b.repository("frontend")); !done || result.FailedService != "frontend" {
		t.Fatal("unscanned build accepted")
	}
	builder["image"] = "other"
	if verifyRun(pod, expected) == nil {
		t.Fatal("legacy ownership check bypassed")
	}
}
