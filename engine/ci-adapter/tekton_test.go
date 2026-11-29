package main

import (
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestPipelineRun(t *testing.T) {
	b := sampleBuild()
	run := pipelineRun(&b, "frontend")
	if run.GetName() != "openpage-"+b.ID+"-frontend" || run.GetNamespace() != "openpage-ci" ||
		run.GetAPIVersion() != "tekton.dev/v1" || run.GetKind() != "PipelineRun" {
		t.Fatalf("unexpected metadata: %+v", run.Object["metadata"])
	}
	want := map[string]any{
		"pipelineRef": map[string]any{"name": "openpage-build-image"},
		"taskRunTemplate": map[string]any{"serviceAccountName": "openpage-builder", "podTemplate": map[string]any{
			"automountServiceAccountToken": false, "securityContext": map[string]any{
				"runAsUser": int64(1000), "runAsGroup": int64(1000), "fsGroup": int64(1000),
				"seccompProfile": map[string]any{"type": "RuntimeDefault"},
			},
		}},
		"timeouts": map[string]any{"pipeline": "2h25m", "tasks": "2h20m"},
		"params": []any{
			map[string]any{"name": "repository-url", "value": b.RepoURL},
			map[string]any{"name": "commit-sha", "value": b.SHA},
			map[string]any{"name": "dockerfile", "value": "web/Dockerfile"},
			map[string]any{"name": "context", "value": "web"},
			map[string]any{"name": "image-repository", "value": "ghcr.io/openpage-dot-rf/" + b.ProjectID + "-frontend"},
			map[string]any{"name": "image-tag", "value": b.ID},
		},
		"workspaces": []any{map[string]any{
			"name": "shared", "volumeClaimTemplate": map[string]any{"spec": map[string]any{
				"storageClassName": "longhorn", "accessModes": []any{"ReadWriteOnce"},
				"resources": map[string]any{"requests": map[string]any{"storage": "6Gi"}},
			}},
		}},
	}
	if !reflect.DeepEqual(run.Object["spec"], want) {
		t.Fatalf("unexpected spec: %+v", run.Object["spec"])
	}
	existing := run.DeepCopy()
	existing.SetUID("run-uid")
	_ = unstructured.SetNestedField(existing.Object, "2h25m0s", "spec", "timeouts", "pipeline")
	_ = unstructured.SetNestedField(existing.Object, "Cancelled", "spec", "status")
	if err := verifyRun(existing, run); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(existing.Object, "other-pipeline", "spec", "pipelineRef", "name")
	if err := verifyRun(existing, run); err == nil {
		t.Fatal("accepted another pipeline")
	}
}

func TestImageResult(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	repo := "ghcr.io/openpage-dot-rf/project-frontend"
	for _, tc := range []struct {
		name, ref, digest string
		duplicate, want   bool
	}{
		{"valid", repo + "@" + digest, digest, false, true},
		{"wrong repository", repo + "-other@" + digest, digest, false, false},
		{"wrong digest", repo + "@" + digest, "sha256:" + strings.Repeat("b", 64), false, false},
		{"tagged", repo + ":latest@" + digest, digest, false, false},
		{"missing digest", repo + "@" + digest, "", false, false},
		{"duplicate digest", repo + "@" + digest, digest, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := &unstructured.Unstructured{Object: map[string]any{}}
			results := []any{
				map[string]any{"name": "image-digest", "value": tc.digest},
				map[string]any{"name": "image-reference", "value": tc.ref},
			}
			if tc.duplicate {
				results = append(results, results[0])
			}
			_ = unstructured.SetNestedSlice(run.Object, results, "status", "results")
			ref, err := imageResult(run, repo)
			if tc.want && (err != nil || ref != tc.ref) || !tc.want && err == nil {
				t.Fatalf("got %q, %v", ref, err)
			}
		})
	}
}
