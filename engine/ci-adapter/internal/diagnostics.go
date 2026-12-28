package ciadapter

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/buildlog"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

type diagnostics struct {
	pods   dynamic.ResourceInterface
	client *http.Client
	base   string
}

func newDiagnostics(config *rest.Config, client dynamic.Interface) (*diagnostics, error) {
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, err
	}
	reader := *httpClient
	reader.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &diagnostics{client.Resource(buildPods).Namespace(namespace), &reader, strings.TrimSuffix(config.Host, "/")}, nil
}

func (d *diagnostics) tail(ctx context.Context, pod, container string) (string, bool) {
	path := d.base + "/api/v1/namespaces/" + namespace + "/pods/" + url.PathEscape(pod) + "/log?tailLines=120&limitBytes=32768&container=" + url.QueryEscape(container)
	req, err := http.NewRequestWithContext(ctx, "GET", path, nil)
	if err != nil {
		return "", false
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32768))
	return string(data), err == nil
}

var stages = map[string]string{
	"checkout": "checkout", "build": "build", "scan": "scan",
	"step-clone": "checkout", "step-prepare-tools": "build", "step-kaniko": "build", "step-trivy": "scan", "step-skopeo": "publish",
}

func str(m map[string]any, fields ...string) string {
	v, _, _ := unstructured.NestedString(m, fields...)
	return v
}

func (d *diagnostics) steps(ctx context.Context, pod *unstructured.Unstructured) buildlog.Log {
	var log buildlog.Log
	for _, key := range []string{"initContainerStatuses", "containerStatuses"} {
		statuses, _, _ := unstructured.NestedSlice(pod.Object, "status", key)
		for _, item := range statuses {
			status, _ := item.(map[string]any)
			name := str(status, "name")
			stage, known := stages[name]
			if !known {
				continue
			}
			state, ok, _ := unstructured.NestedMap(status, "state", "terminated")
			if !ok {
				state, ok, _ = unstructured.NestedMap(status, "state", "waiting")
				if !ok || buildlog.Reason(str(state, "reason")) == "Unknown" {
					continue
				}
			}
			step := buildlog.Step{Stage: stage, Reason: buildlog.Reason(str(state, "reason"))}
			if code, ok, _ := unstructured.NestedInt64(state, "exitCode"); ok {
				step.ExitCode = &code
			}
			step.Add(str(state, "message"))
			if text, ok := d.tail(ctx, pod.GetName(), name); ok {
				step.Add(text)
			} else {
				step.Events = append(step.Events, "Logs unavailable")
			}
			step.Limit()
			log = append(log, step)
		}
	}
	if reason := str(pod.Object, "status", "reason"); reason != "" {
		log = append(log, buildlog.Step{Stage: "pipeline", Reason: buildlog.Reason(reason)})
	}
	return log
}

func (d *diagnostics) collect(ctx context.Context, run *unstructured.Unstructured, failed bool) buildlog.Log {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var log buildlog.Log
	if run.GetKind() == "Pod" {
		log = d.steps(ctx, run)
	} else {
		// Читаем логи только у Pod, которыми владеют TaskRun этого PipelineRun.
		refs, _, _ := unstructured.NestedSlice(run.Object, "status", "childReferences")
		tasks := map[string]bool{}
		for _, ref := range refs {
			row, _ := ref.(map[string]any)
			if str(row, "kind") == "TaskRun" {
				tasks[str(row, "name")] = true
			}
		}
		pods, err := d.pods.List(ctx, metav1.ListOptions{LabelSelector: "tekton.dev/pipelineRun=" + run.GetName(), Limit: 10})
		if err == nil {
			sort.Slice(pods.Items, func(i, j int) bool {
				return pods.Items[i].GetCreationTimestamp().Time.Before(pods.Items[j].GetCreationTimestamp().Time)
			})
			for i := range pods.Items {
				pod := &pods.Items[i]
				owner := metav1.GetControllerOf(pod)
				if owner == nil || owner.Kind != "TaskRun" || !tasks[owner.Name] || pod.GetLabels()["tekton.dev/pipelineRun"] != run.GetName() {
					continue
				}
				log = append(log, d.steps(ctx, pod)...)
			}
		}
		if len(log) == 0 {
			log = append(log, buildlog.Step{Stage: "pipeline", Reason: "Unknown", Events: []string{"Logs unavailable"}})
		}
		if failed {
			conditions, _, _ := unstructured.NestedSlice(run.Object, "status", "conditions")
			for _, item := range conditions {
				c, _ := item.(map[string]any)
				if str(c, "type") == "Succeeded" && str(c, "status") == "False" {
					log = append(log, buildlog.Step{Stage: "pipeline", Reason: buildlog.Reason(str(c, "reason"))})
				}
			}
		}
	}
	if failed && (str(run.Object, "status", "phase") == "Succeeded" || pipelineSucceeded(run)) {
		reason := "InvalidDigest"
		if run.GetKind() == "Pod" && legacyBuilder(run) {
			reason = "ScanRequired"
		}
		log = append(log, buildlog.Step{Stage: "pipeline", Reason: reason})
	}
	if len(log) == 0 {
		log = append(log, buildlog.Step{Stage: "pipeline", Reason: "Unknown", Events: []string{"Logs unavailable"}})
	}
	if len(log) > 8 {
		log = log[len(log)-8:]
	}
	return log
}

func pipelineSucceeded(run *unstructured.Unstructured) bool {
	status, _ := succeededCondition(run)
	return status == "True"
}
