package deployscheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGHCRCleanupChecksOwnershipAndConfirmsAbsence(t *testing.T) {
	var deletes atomic.Int32
	frontend := cleanupID + "-frontend"
	backend := cleanupID + "-backend"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer packages-token" || r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Error("missing the GitHub Packages authentication or API version")
		}
		switch r.URL.Path {
		case ghcrOrgPackages:
			if r.Method != "GET" || r.URL.Query().Get("package_type") != "container" {
				t.Error("expected a GitHub Packages access check")
			}
			w.Header().Set("X-OAuth-Scopes", "read:packages, delete:packages")
			_, _ = fmt.Fprint(w, "[]")
		case ghcrOrgPackages + "/container/" + frontend:
			if r.Method == "DELETE" {
				deletes.Add(1)
				w.WriteHeader(204)
				return
			}
			if deletes.Load() != 0 {
				w.WriteHeader(404)
				return
			}
			packageMetadata(w, frontend, ghcrOrganization)
		case ghcrOrgPackages + "/container/" + backend:
			if r.Method != "GET" {
				t.Error("deleted an absent package")
			}
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected GitHub operation %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	api, _ := newAPIClient(server.URL, "packages-token", time.Second)
	cleaner := ghcrCleaner{api: api}
	for range 2 {
		if err := cleaner.deletePackages(context.Background(), cleanupID); err != nil {
			t.Fatal(err)
		}
	}
	if deletes.Load() != 1 {
		t.Fatalf("DELETE requests = %d, want 1", deletes.Load())
	}
}

func TestGHCRCleanupRejectsMismatchedMetadataAndMissingScope(t *testing.T) {
	for _, mode := range []string{"wrong-owner", "wrong-name", "missing-scope", "masked-authorization"} {
		t.Run(mode, func(t *testing.T) {
			frontend := cleanupID + "-frontend"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("delete issued without package ownership: %s %s", r.Method, r.URL.Path)
				}
				if r.URL.Path == ghcrOrgPackages {
					switch mode {
					case "missing-scope":
						w.Header().Set("X-OAuth-Scopes", "read:packages")
					case "masked-authorization":
						w.WriteHeader(404)
						return
					default:
						w.Header().Set("X-OAuth-Scopes", "read:packages, delete:packages")
					}
					_, _ = fmt.Fprint(w, "[]")
					return
				}
				switch mode {
				case "wrong-owner":
					packageMetadata(w, frontend, "other-organization")
				case "wrong-name":
					packageMetadata(w, secondID+"-frontend", ghcrOrganization)
				default:
					t.Error("package accessed without permission preflight")
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			api, _ := newAPIClient(server.URL, "packages-token", time.Second)
			if err := (ghcrCleaner{api: api}).deletePackages(context.Background(), cleanupID); err == nil {
				t.Fatal("package cleanup should fail closed")
			}
		})
	}
}

func TestGHCRCleanupWaitsForAbsenceAndDoesNotExposeErrorBodies(t *testing.T) {
	name := cleanupID + "-frontend"
	var deleted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == ghcrOrgPackages:
			w.Header().Set("X-OAuth-Scopes", "read:packages, delete:packages")
			_, _ = fmt.Fprint(w, "[]")
		case r.Method == "DELETE":
			deleted.Store(true)
			w.WriteHeader(204)
		case deleted.Load():
			w.WriteHeader(403)
			_, _ = fmt.Fprint(w, "secret-marker")
		default:
			packageMetadata(w, name, ghcrOrganization)
		}
	}))
	defer server.Close()
	api, _ := newAPIClient(server.URL, "packages-token", time.Second)
	err := (ghcrCleaner{api: api}).deletePackages(context.Background(), cleanupID)
	if !deleted.Load() || err == nil || !strings.Contains(err.Error(), "HTTP 403") ||
		strings.Contains(err.Error(), "secret-marker") {
		t.Fatalf("unexpected result: %v", err)
	}
}

func packageMetadata(w http.ResponseWriter, name, owner string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": 1, "name": name, "package_type": "container", "owner": map[string]string{"login": owner},
	})
}
