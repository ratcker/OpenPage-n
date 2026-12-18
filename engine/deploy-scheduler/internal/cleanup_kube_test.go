package deployscheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestNamespaceCleanupWaitsForStorageAfterRestart(t *testing.T) {
	dir := t.TempDir()
	namespace := "openpage-" + cleanupID
	const uid, handle = "namespace-uid", "project-volume"
	var phase, deletes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		stage := phase.Load()
		if r.Method == "DELETE" {
			deletes.Add(1)
			var opts metav1.DeleteOptions
			if r.URL.Path != "/api/v1/namespaces/"+namespace ||
				json.NewDecoder(r.Body).Decode(&opts) != nil || opts.Preconditions == nil ||
				opts.Preconditions.UID == nil || string(*opts.Preconditions.UID) != uid {
				t.Error("DELETE must target the project namespace with its original UID")
			}
			record, err := loadInventory(dir, cleanupFile(cleanupID))
			if err != nil || record == nil || !record.PVs["project-pv"] || !record.Volumes[handle] ||
				record.PVs["foreign-pv"] || record.Volumes["foreign-volume"] {
				t.Errorf("inventory must be saved before DELETE: %+v (%v)", record, err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
			return
		}
		switch r.URL.Path {
		case "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/" + namespace:
			if stage == 0 {
				replyObject(w, "Application", "argoproj.io/v1alpha1", map[string]any{"name": namespace, "deletionTimestamp": "2026-01-01T00:00:00Z"})
				return
			}
			replyNotFound(w)
		case "/api/v1/namespaces/" + namespace:
			if stage >= 2 && stage < 8 {
				replyNotFound(w)
				return
			}
			metadata := map[string]any{"name": namespace, "uid": uid, "labels": map[string]string{"openpage/project-id": cleanupID}}
			if stage == 1 {
				metadata["deletionTimestamp"] = "2026-01-01T00:00:00Z"
			}
			if stage == 8 {
				metadata["uid"] = "different-namespace-uid"
			}
			replyObject(w, "Namespace", "v1", metadata)
		case "/api/v1/namespaces/" + namespace + "/persistentvolumeclaims":
			if stage <= 1 {
				replyList(w, "PersistentVolumeClaim", "v1", map[string]any{
					"metadata": map[string]string{"name": "postgresql-data", "uid": "claim-uid"},
				})
				return
			}
			replyList(w, "PersistentVolumeClaim", "v1")
		case "/api/v1/persistentvolumes":
			items := []map[string]any{pvObject("foreign-pv", "other-namespace", "foreign-volume")}
			if stage <= 2 {
				items = append(items, pvObject("project-pv", namespace, handle))
			}
			replyList(w, "PersistentVolume", "v1", items...)
		case "/apis/storage.k8s.io/v1/volumeattachments":
			if stage == 4 {
				replyList(w, "VolumeAttachment", "storage.k8s.io/v1", map[string]any{
					"metadata": map[string]string{"name": "csi-attached"},
					"spec":     map[string]any{"source": map[string]string{"persistentVolumeName": "project-pv"}},
				})
				return
			}
			replyList(w, "VolumeAttachment", "storage.k8s.io/v1")
		case "/apis/longhorn.io/v1beta2/namespaces/longhorn-system/volumes":
			items := []map[string]any{{"metadata": map[string]string{"name": "foreign-volume"}}}
			if stage <= 3 {
				items = append(items, map[string]any{"metadata": map[string]string{"name": handle}})
			}
			replyList(w, "Volume", "longhorn.io/v1beta2", items...)
		default:
			const prefix = "/apis/longhorn.io/v1beta2/namespaces/longhorn-system/"
			resource := strings.TrimPrefix(r.URL.Path, prefix)
			kind := map[string]string{"engines": "Engine", "replicas": "Replica", "volumeattachments": "VolumeAttachment", "snapshots": "Snapshot", "sharemanagers": "ShareManager"}[resource]
			if kind == "" {
				t.Errorf("unexpected Kubernetes request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(400)
				return
			}
			if stage == 5 && resource == "replicas" {
				replyList(w, kind, "longhorn.io/v1beta2", map[string]any{
					"metadata": map[string]string{"name": "project-replica"}, "spec": map[string]string{"volumeName": handle},
				})
				return
			}
			if stage == 6 && resource == "snapshots" {
				replyList(w, kind, "longhorn.io/v1beta2", map[string]any{
					"metadata": map[string]string{"name": "project-snapshot"}, "spec": map[string]string{"volume": handle},
				})
				return
			}
			replyList(w, kind, "longhorn.io/v1beta2", map[string]any{
				"metadata": map[string]string{"name": "foreign-resource"},
				"spec":     map[string]string{"volume": "foreign-volume", "volumeName": "foreign-volume"},
			})
		}
	}))
	defer server.Close()
	client, err := dynamic.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cleaner := kubeCleaner{client: client, stateDir: dir}
	if done, err := cleaner.applicationGone(ctx, cleanupID); done || err != nil {
		t.Fatalf("Application still exists: done=%v err=%v", done, err)
	}
	for stage := int32(0); stage <= 7; stage++ {
		phase.Store(stage)
		cleaner := kubeCleaner{client: client, stateDir: dir}
		if done, err := cleaner.cleanNamespace(ctx, cleanupID); done != (stage == 7) || err != nil {
			t.Fatalf("stage %d: done=%v err=%v", stage, done, err)
		}
	}
	if done, err := cleaner.applicationGone(ctx, cleanupID); !done || err != nil {
		t.Fatalf("expected absent Application: done=%v err=%v", done, err)
	}
	phase.Store(8)
	if done, err := cleaner.cleanNamespace(ctx, cleanupID); done || err == nil {
		t.Fatalf("recreated namespace was accepted: done=%v err=%v", done, err)
	}
	if deletes.Load() != 1 {
		t.Fatalf("namespace DELETE called %d times", deletes.Load())
	}
}

func TestNamespaceCleanupRejectsNamespaceWithoutProjectLabel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/namespaces/openpage-"+cleanupID {
			t.Errorf("unexpected Kubernetes request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		replyObject(w, "Namespace", "v1", map[string]any{"name": "openpage-" + cleanupID, "uid": "foreign"})
	}))
	defer server.Close()
	client, err := dynamic.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	k := kubeCleaner{client: client, stateDir: t.TempDir()}
	if done, err := k.cleanNamespace(context.Background(), cleanupID); done || err == nil {
		t.Fatalf("namespace ownership was not verified: done=%v err=%v", done, err)
	}
}

func pvObject(name, namespace, handle string) map[string]any {
	return map[string]any{
		"metadata": map[string]string{"name": name},
		"spec": map[string]any{
			"claimRef": map[string]string{"namespace": namespace},
			"csi":      map[string]string{"driver": longhornDriver, "volumeHandle": handle},
		},
	}
}

func replyList(w http.ResponseWriter, kind, version string, items ...map[string]any) {
	if items == nil {
		items = []map[string]any{}
	}
	for _, item := range items {
		item["kind"], item["apiVersion"] = kind, version
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "kind": kind + "List", "apiVersion": version})
}

func replyObject(w http.ResponseWriter, kind, version string, metadata map[string]any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": kind, "apiVersion": version, "metadata": metadata})
}

func replyNotFound(w http.ResponseWriter) {
	w.WriteHeader(404)
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
}
