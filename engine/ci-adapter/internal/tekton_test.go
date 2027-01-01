package ciadapter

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

func TestVerifyRunAcceptsTektonDefaults(t *testing.T) {
	b := sampleBuild()
	expected := pipelineRun(&b, "frontend")
	for _, metadata := range []map[string]any{{}, {"creationTimestamp": nil}} {
		run := expected.DeepCopy()
		run.SetUID("run-uid")
		applyTektonDefaults(run)
		pvcTemplate(run)["metadata"] = metadata
		before := run.DeepCopy()
		if err := verifyRun(run, expected); err != nil {
			t.Fatalf("PVC metadata %v: %v", metadata, err)
		}
		if !reflect.DeepEqual(run, before) {
			t.Fatal("verification mutated the server object")
		}
	}
}

func TestVerifyRunRejectsSpecChangesAfterDefaulting(t *testing.T) {
	b := sampleBuild()
	expected := pipelineRun(&b, "frontend")
	for _, tc := range []struct {
		name, section, field string
		value                any
	}{
		{"commit SHA", "commit-sha", "value", strings.Repeat("b", 40)},
		{"Dockerfile", "dockerfile", "value", "Dockerfile.other"},
		{"image repository", "image-repository", "value", "ghcr.io/other/image"},
		{"image tag", "image-tag", "value", "latest"},
		{"workspace name", "workspace", "name", "other"},
		{"storage class", "claim spec", "storageClassName", "other"},
		{"PVC annotations", "claim", "metadata", map[string]any{"annotations": map[string]any{"example.org/provisioner": "other"}}},
		{"invalid PVC metadata", "claim", "metadata", []any{}},
		{"nonempty PVC status", "claim", "status", map[string]any{"phase": "Bound"}},
		{"ServiceAccount", "taskRunTemplate", "serviceAccountName", "default"},
		{"automount token", "podTemplate", "automountServiceAccountToken", true},
		{"run as root", "securityContext", "runAsUser", int64(0)},
		{"seccomp profile", "securityContext", "seccompProfile", map[string]any{"type": "Unconfined"}},
		{"task override", "spec", "taskRunSpecs", []any{map[string]any{"pipelineTaskName": "build", "serviceAccountName": "default"}}},
		{"different timeout", "timeouts", "tasks", "2h21m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := expected.DeepCopy()
			run.SetUID("run-uid")
			applyTektonDefaults(run)
			spec := run.Object["spec"].(map[string]any)
			taskRun := spec["taskRunTemplate"].(map[string]any)
			pod := taskRun["podTemplate"].(map[string]any)
			claim := pvcTemplate(run)
			sections := map[string]map[string]any{
				"spec": spec, "timeouts": spec["timeouts"].(map[string]any),
				"workspace": spec["workspaces"].([]any)[0].(map[string]any),
				"claim":     claim, "claim spec": claim["spec"].(map[string]any),
				"taskRunTemplate": taskRun, "podTemplate": pod,
				"securityContext": pod["securityContext"].(map[string]any),
			}
			for _, item := range spec["params"].([]any) {
				param := item.(map[string]any)
				sections[param["name"].(string)] = param
			}
			sections[tc.section][tc.field] = tc.value
			if err := verifyRun(run, expected); err == nil || !strings.Contains(err.Error(), "отличается от ожидаемой") {
				t.Fatalf("expected a spec mismatch, got %v", err)
			}
		})
	}
}

func pvcTemplate(run *unstructured.Unstructured) map[string]any {
	spec := run.Object["spec"].(map[string]any)
	return spec["workspaces"].([]any)[0].(map[string]any)["volumeClaimTemplate"].(map[string]any)
}

func applyTektonDefaults(run *unstructured.Unstructured) {
	pvc := pvcTemplate(run)
	pvc["metadata"] = map[string]any{}
	pvc["status"] = map[string]any{}
	_ = unstructured.SetNestedField(run.Object, "2h25m0s", "spec", "timeouts", "pipeline")
	_ = unstructured.SetNestedField(run.Object, "2h20m0s", "spec", "timeouts", "tasks")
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

func TestLongServiceNames(t *testing.T) {
	b := sampleBuild()
	prefix := strings.Repeat("a", 62)
	b.Config.Services = map[string]serviceConfig{
		prefix + "b": {Dockerfile: "Dockerfile", Context: "."},
		prefix + "c": {Dockerfile: "worker/Dockerfile", Context: "worker"},
	}
	for service := range b.Config.Services {
		run := pipelineRun(&b, service)
		if len(run.GetName()) > 63 || run.GetLabels()["openpage.rf/service"] != service ||
			run.GetName() != localBuildPod(&b, service).GetName() {
			t.Fatalf("некорректное имя запуска для %s", service)
		}
		b.PipelineRuns[service] = run.GetName()
	}
	if err := b.validate(); err != nil || b.PipelineRuns[prefix+"b"] == b.PipelineRuns[prefix+"c"] {
		t.Fatalf("не удалось восстановить разные запуски сборки: %v", err)
	}
}
