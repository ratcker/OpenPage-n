package ciadapter

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	namespace     = "openpage-ci"
	tektonVersion = "tekton.dev/v1"
	pipelineName  = "openpage-build-image"
)

var (
	pipelineRuns  = schema.GroupVersionResource{Group: "tekton.dev", Version: "v1", Resource: "pipelineruns"}
	volumeClaims  = schema.GroupVersionResource{Version: "v1", Resource: "persistentvolumeclaims"}
	digestPattern = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
)

func runName(buildID, service string) string {
	name := "openpage-" + buildID + "-" + service
	// Tekton использует имя запуска и в метках Kubernetes длиной до 63 символов.
	if len(name) > 63 {
		sum := sha256.Sum256([]byte(name))
		return fmt.Sprintf("openpage-%x", sum[:16])
	}
	return name
}

func imageRepository(projectID, service string) string {
	return "ghcr.io/openpage-dot-rf/" + projectID + "-" + service
}

func pipelineRun(b *build, service string) *unstructured.Unstructured {
	config := b.Config.Services[service]
	params := []any{}
	for _, p := range []struct{ name, value string }{
		{"repository-url", b.RepoURL},
		{"commit-sha", b.SHA},
		{"dockerfile", config.Dockerfile},
		{"context", config.Context},
		{"image-repository", imageRepository(b.ProjectID, service)},
		{"image-tag", b.ID},
	} {
		params = append(params, map[string]any{"name": p.name, "value": p.value})
	}
	run := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": tektonVersion,
		"kind":       "PipelineRun",
		"spec": map[string]any{
			"pipelineRef": map[string]any{"name": pipelineName},
			"taskRunTemplate": map[string]any{
				"serviceAccountName": "openpage-builder",
				"podTemplate": map[string]any{
					"automountServiceAccountToken": false,
					"securityContext": map[string]any{
						"runAsUser": int64(1000), "runAsGroup": int64(1000), "fsGroup": int64(1000),
						"seccompProfile": map[string]any{"type": "RuntimeDefault"},
					},
				},
			},
			"timeouts": map[string]any{"pipeline": "2h25m", "tasks": "2h20m"},
			"params":   params,
			"workspaces": []any{map[string]any{
				"name": "shared",
				"volumeClaimTemplate": map[string]any{"spec": map[string]any{
					"storageClassName": "longhorn",
					"accessModes":      []any{"ReadWriteOnce"},
					"resources":        map[string]any{"requests": map[string]any{"storage": "6Gi"}},
				}},
			}},
		},
	}}
	setRunMetadata(run, b, service)
	return run
}

func setRunMetadata(run *unstructured.Unstructured, b *build, service string) {
	run.SetNamespace(namespace)
	run.SetName(runName(b.ID, service))
	run.SetLabels(map[string]string{
		"app.kubernetes.io/managed-by": "openpage-ci-adapter",
		"openpage.rf/build-id":         b.ID,
		"openpage.rf/project-id":       b.ProjectID,
		"openpage.rf/service":          service,
	})
}

func verifyRun(run, expected *unstructured.Unstructured) error {
	if run.GetName() != expected.GetName() || run.GetNamespace() != namespace ||
		run.GetAPIVersion() != expected.GetAPIVersion() || run.GetKind() != expected.GetKind() || run.GetUID() == "" ||
		!containsEntries(run.GetLabels(), expected.GetLabels()) {
		return fmt.Errorf("у ресурса %s %s другой владелец", expected.GetKind(), expected.GetName())
	}
	if expected.GetKind() == "Pod" {
		return verifyPodSpec(run, expected)
	}

	spec, _, err := unstructured.NestedMap(run.Object, "spec")
	if err != nil || spec == nil {
		return fmt.Errorf("у PipelineRun %s некорректная спецификация", expected.GetName())
	}
	want, _, _ := unstructured.NestedMap(expected.Object, "spec")
	for _, candidate := range []map[string]any{spec, want} {
		normalizeRunSpec(candidate)
	}
	if !reflect.DeepEqual(spec, want) {
		return fmt.Errorf("спецификация PipelineRun %s отличается от ожидаемой", expected.GetName())
	}
	return nil
}

func normalizeRunSpec(spec map[string]any) {
	for _, field := range []string{"pipeline", "tasks"} {
		value, _, _ := unstructured.NestedString(spec, "timeouts", field)
		if duration, err := time.ParseDuration(value); err == nil {
			_ = unstructured.SetNestedField(spec, duration.String(), "timeouts", field)
		}
	}

	// Tekton может записать незаполненные поля встроенного PVC как пустые объекты.
	workspaces, _ := spec["workspaces"].([]any)
	for _, item := range workspaces {
		workspace, _ := item.(map[string]any)
		pvc, _ := workspace["volumeClaimTemplate"].(map[string]any)
		if metadata, ok := pvc["metadata"].(map[string]any); ok &&
			(len(metadata) == 0 || reflect.DeepEqual(metadata, map[string]any{"creationTimestamp": nil})) {
			delete(pvc, "metadata")
		}
		if status, ok := pvc["status"].(map[string]any); ok && len(status) == 0 {
			delete(pvc, "status")
		}
	}

	// Через spec.status Tekton принимает команды управления, в том числе отмену.
	delete(spec, "status")
	if spec["managedBy"] == "tekton.dev/pipeline" {
		delete(spec, "managedBy")
	}
}

func succeededCondition(run *unstructured.Unstructured) (string, error) {
	conditions, _, err := unstructured.NestedSlice(run.Object, "status", "conditions")
	if err != nil {
		return "", errors.New("некорректный список условий PipelineRun")
	}
	var status string
	for _, condition := range conditions {
		fields, ok := condition.(map[string]any)
		if !ok {
			return "", errors.New("некорректное условие PipelineRun")
		}
		if fields["type"] == "Succeeded" {
			value, _ := fields["status"].(string)
			if status != "" || (value != "True" && value != "False" && value != "Unknown") {
				return "", errors.New("некорректное условие Succeeded")
			}
			status = value
		}
	}
	return status, nil
}

func imageResult(run *unstructured.Unstructured, repository string) (string, error) {
	results, _, err := unstructured.NestedSlice(run.Object, "status", "results")
	if err != nil {
		return "", errors.New("некорректный список результатов PipelineRun")
	}
	values := map[string]string{}
	for _, result := range results {
		fields, ok := result.(map[string]any)
		if !ok {
			return "", errors.New("некорректный результат PipelineRun")
		}
		name, _ := fields["name"].(string)
		if name != "image-digest" && name != "image-reference" {
			continue
		}
		value, ok := fields["value"].(string)
		if _, duplicate := values[name]; !ok || duplicate {
			return "", fmt.Errorf("некорректный или повторяющийся результат PipelineRun %s", name)
		}
		values[name] = value
	}
	digest, ref := values["image-digest"], values["image-reference"]
	if !digestPattern.MatchString(digest) || ref != repository+"@"+digest {
		return "", errors.New("репозиторий или дайджест собранного образа не соответствует ожидаемому")
	}
	return ref, nil
}

func validImageReference(ref, repository string) bool {
	repo, digest, ok := strings.Cut(ref, "@")
	return ok && repo == repository && digestPattern.MatchString(digest)
}

func ownedByRun(pvc metav1.Object, name string) bool {
	for _, owner := range pvc.GetOwnerReferences() {
		group, _, _ := strings.Cut(owner.APIVersion, "/")
		if group == pipelineRuns.Group && owner.Kind == "PipelineRun" && owner.Name == name {
			return true
		}
	}
	return false
}
