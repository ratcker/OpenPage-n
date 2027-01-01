package deployscheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestLocalSchedulerWithoutGitOps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
clusters:
- name: local
  cluster:
    server: https://k3s:6443
contexts:
- name: local
  context:
    cluster: local
    user: scheduler
current-context: local
users:
- name: scheduler
  user:
    token: local-only
`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCHEDULER_STATE_DIR", dir)
	t.Setenv("SCHEDULER_CHART_DIR", testChart)
	t.Setenv("SCHEDULER_LOCAL_KUBECONFIG", path)
	t.Setenv("ENGINE_SCHEDULER_TOKEN", "engine")
	t.Setenv("DJANGO_SCHEDULER_TOKEN", "django")
	t.Setenv("DJANGO_API_URL", "http://backend:8000")
	t.Setenv("GITOPS_REPO_URL", "")
	t.Setenv("GITOPS_EXCLUSIVE_PROJECT_PATHS", "invalid")
	s, err := configureScheduler(time.Second, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.writer.(localCluster); !ok || !s.exclusiveProjectPaths || s.cleanup == nil {
		t.Fatal("local scheduler not configured")
	}
	t.Setenv("SCHEDULER_LOCAL_KUBECONFIG", "")
	if _, err := configureScheduler(time.Second, time.Second, time.Second); err == nil {
		t.Fatal("default mode must still validate GitOps settings")
	}
}

func TestLocalDelivery(t *testing.T) {
	requireHelm(t)
	ctx := context.Background()
	d := sampleDelivery(t)
	d.Config.Hostname = "demo.localhost"
	for service := range d.Images {
		d.Images[service] = "registry:5000/openpage/" + d.ProjectID + "-" + service + "@sha256:" + strings.Repeat("a", 64)
	}
	d.Config.PostgreSQL.Enabled = true
	db := &postgresSettings{Host: "postgresql", Port: 5432, Database: "app", User: "app", EncryptedPassword: ciphertext()}
	first, err := renderDelivery(ctx, testChart, d, db)
	if err != nil {
		t.Fatal(err)
	}
	release, err := localManifests(d.ProjectID, first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := localManifests(d.ID, first); err == nil {
		t.Fatal("accepted a different project's namespace")
	}
	if release.objects[0].GetName() != "project-internal" {
		t.Fatal("изоляцию нужно применить до запуска сервисов")
	}
	gatewayPolicies := 0
	var ingress, pvc, sealed bool
	for _, obj := range release.objects {
		switch obj.GetKind() {
		case "NetworkPolicy":
			if obj.GetName() == "project-internal" {
				continue
			}
			gatewayPolicies++
			data, _ := obj.MarshalJSON()
			if !strings.Contains(string(data), `"kubernetes.io/metadata.name":"kube-system"`) ||
				!strings.Contains(string(data), `"app.kubernetes.io/name":"traefik"`) {
				t.Fatalf("политика %s не настроена на Traefik", obj.GetName())
			}
		case "Ingress":
			data, _ := obj.MarshalJSON()
			ingress = field(obj, "spec", "ingressClassName") == "traefik" &&
				strings.Contains(string(data), `"host":"demo.localhost"`) &&
				strings.Contains(string(data), `"number":8080`) &&
				strings.Contains(string(data), `"number":8000`) && strings.Contains(string(data), `"path":"/api"`)
		case "PersistentVolumeClaim":
			pvc = field(obj, "spec", "storageClassName") == "local-path"
		case "SealedSecret":
			sealed = field(obj, "spec", "encryptedData", "password") == ciphertext()
		}
	}
	if gatewayPolicies != 2 {
		t.Fatalf("ожидались правила для обоих сервисов, получено %d", gatewayPolicies)
	}
	if !ingress || !pvc || !sealed {
		t.Fatalf("local ingress=%v, local-path=%v, sealed secret=%v", ingress, pvc, sealed)
	}
	namespace := "openpage-" + d.ProjectID
	nsPath := "/api/v1/namespaces/" + namespace
	store := map[string]*unstructured.Unstructured{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		key := r.URL.Path
		switch r.Method {
		case "GET":
			if key == nsPath {
				if store[key] == nil {
					replyNotFound(w)
				} else {
					_ = json.NewEncoder(w).Encode(store[key])
				}
				return
			}
			if key == "/api/v1/persistentvolumes" {
				replyList(w, "PersistentVolume", "v1")
				return
			}
			if r.URL.Query().Get("labelSelector") != localOwner+"="+d.ProjectID {
				t.Error("must only list local project resources")
			}
			for kind, gvr := range localResources {
				if path.Base(key) == gvr.Resource {
					var items []map[string]any
					for entry, obj := range store {
						if path.Dir(entry) == key {
							items = append(items, obj.Object)
						}
					}
					replyList(w, kind, gvr.GroupVersion().String(), items...)
					return
				}
			}
		case "POST", "PATCH":
			var obj unstructured.Unstructured
			if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if r.Method == "POST" && key == "/api/v1/namespaces" {
				key = nsPath
			} else if store[nsPath] == nil || obj.GetNamespace() != namespace || r.URL.Query().Get("fieldManager") != "openpage-local" {
				t.Error("expected apply within existing project namespace")
			}
			obj.SetUID("uid")
			store[key] = &obj
			_ = json.NewEncoder(w).Encode(&obj)
			return
		case "DELETE":
			var opts metav1.DeleteOptions
			if store[key] == nil || json.NewDecoder(r.Body).Decode(&opts) != nil ||
				opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != "uid" {
				t.Error("unsafe delete")
			}
			delete(store, key)
			w.WriteHeader(204)
			return
		}
		t.Errorf("unexpected request: %s %s", r.Method, key)
		w.WriteHeader(400)
	}))
	defer server.Close()
	client, err := dynamic.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
	if err != nil {
		t.Fatal(err)
	}
	cluster := localCluster{client}
	if err := cluster.Write(ctx, d.ProjectID, first); err != nil {
		t.Fatal(err)
	}
	if ok, err := cluster.MatchesRemote(ctx, d.ProjectID, first); err != nil || !ok {
		t.Fatalf("could not recover applied release: %v", err)
	}

	delete(d.Config.Services, "frontend")
	delete(d.Images, "frontend")
	d.Config.PostgreSQL.Enabled = false
	d.ConfigRevision++
	second, err := renderDelivery(ctx, testChart, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := cluster.MatchesRemote(ctx, d.ProjectID, second); err != nil || ok {
		t.Fatalf("unexpected match for new release: %v", err)
	}
	if err := cluster.Write(ctx, d.ProjectID, second); err != nil {
		t.Fatal(err)
	}
	if len(store) != len(second)+1 || store[nsPath+"/persistentvolumeclaims/postgresql-data"] == nil {
		t.Error("expected stale workloads to be removed and PVC retained")
	}
	for i := 0; i < 2; i++ {
		if ok, err := cluster.runStep(ctx, projectDeletion{ID: d.ProjectID}, "namespace"); err != nil || ok != (i == 1) {
			t.Fatalf("namespace cleanup %d: %v, %v", i, ok, err)
		}
	}
}
