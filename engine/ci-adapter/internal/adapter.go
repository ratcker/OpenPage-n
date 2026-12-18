package ciadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/buildlog"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
)

var serviceOrder = [...]string{"frontend", "backend"}

type adapter struct {
	diagnostics *diagnostics
	engine      *engineClient
	runs        dynamic.ResourceInterface
	pvcs        dynamic.ResourceInterface
	logger      *slog.Logger
}

func (a adapter) run(ctx context.Context, interval time.Duration) {
	wait.UntilWithContext(ctx, func(ctx context.Context) {
		if err := a.reconcile(ctx); err != nil && ctx.Err() == nil {
			a.logger.Warn("CI reconciliation will retry", "error", err)
		}
	}, interval)
}

func (a adapter) reconcile(ctx context.Context) error {
	b, err := a.engine.nextBuild(ctx)
	if err != nil || b == nil {
		return err
	}
	for _, service := range serviceOrder {
		if _, enabled := b.Config.Services[service]; !enabled {
			continue
		}
		if b.Cleanup[service] {
			if b.FailedService == "" && b.ImageDigests[service] == "" {
				return fmt.Errorf("build %s has cleanup without a saved outcome for %s", b.ID, service)
			}
			continue
		}
		if b.FailedService != "" && b.PipelineRuns[service] == "" {
			continue
		}
		done, err := a.reconcileService(ctx, b, service)
		if err != nil {
			return fmt.Errorf("build %s service %s: %w", b.ID, service, err)
		}
		if !done {
			return nil
		}
	}
	status := "succeeded"
	if b.FailedService != "" {
		status = "failed"
	}
	if err := a.engine.patch(ctx, b, buildPatch{Status: status}); err != nil {
		return err
	}
	a.logger.Info("build finished", "build", b.ID, "status", status)
	return nil
}

func (a adapter) reconcileService(ctx context.Context, b *build, service string) (bool, error) {
	var expected *unstructured.Unstructured
	if b.localRegistry != "" {
		expected = localBuildPod(b, service)
	} else {
		expected = pipelineRun(b, service)
	}
	name := expected.GetName()
	if b.PipelineRuns[service] == "" {
		if err := a.engine.patch(ctx, b, buildPatch{PipelineRuns: map[string]string{service: name}}); err != nil {
			return false, err
		}
	}
	if b.ImageDigests[service] == "" && b.FailedService == "" {
		run, err := a.getOrCreateRun(ctx, expected)
		if err != nil {
			return false, err
		}
		if run.GetDeletionTimestamp() != nil {
			return false, errors.New("build run is being deleted before its outcome was saved")
		}
		patch, done, err := a.buildResult(run, b, service)
		if err != nil || !done {
			return false, err
		}
		if a.diagnostics != nil {
			log := a.diagnostics.collect(ctx, run, patch.FailedService != "")
			patch.Diagnostics = map[string]buildlog.Log{service: log}
			if patch.FailedService != "" {
				summary, _ := json.Marshal(log)
				a.logger.Warn("build failed", "build", b.ID, "attempt", b.Attempt, "service", service, "kind", log.Kind(), "steps", string(summary))
			}
		}
		// Deletion is safe only after the API acknowledges the durable outcome.
		if err := a.engine.patch(ctx, b, patch); err != nil {
			return false, err
		}
	}

	clean, err := a.cleanRun(ctx, expected)
	if err != nil || !clean {
		return false, err
	}
	err = a.engine.patch(ctx, b, buildPatch{Cleanup: map[string]bool{service: true}})
	return err == nil, err
}

func (a adapter) buildResult(run *unstructured.Unstructured, b *build, service string) (buildPatch, bool, error) {
	if b.localRegistry != "" {
		patch, done := localPodResult(run, b.repository(service))
		return patch, done, nil
	}
	status, err := succeededCondition(run)
	if err != nil {
		return buildPatch{}, false, err
	}
	var patch buildPatch
	switch status {
	case "True":
		ref, err := imageResult(run, b.repository(service))
		if err != nil {
			a.logger.Warn("invalid image results", "run", run.GetName(), "error", err)
			patch.FailedService = service
		} else {
			patch.ImageDigests = map[string]string{service: ref}
		}
	case "False":
		a.logger.Warn("PipelineRun failed", "run", run.GetName())
		patch.FailedService = service
	default:
		return buildPatch{}, false, nil
	}
	return patch, true, nil
}

func (a adapter) getOrCreateRun(ctx context.Context, expected *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	name := expected.GetName()
	run, err := a.runs.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if expected.GetKind() == "Pod" {
			if err := addRegistryAlias(ctx, expected, a.engine.localRegistry); err != nil {
				return nil, err
			}
		}
		run, err = a.runs.Create(ctx, expected, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			run, err = a.runs.Get(ctx, name, metav1.GetOptions{})
		}
	}
	if err != nil {
		return nil, fmt.Errorf("get or create build run: %w", err)
	}
	return run, verifyRun(run, expected)
}

func (a adapter) cleanRun(ctx context.Context, expected *unstructured.Unstructured) (bool, error) {
	name := expected.GetName()
	run, err := a.runs.Get(ctx, name, metav1.GetOptions{})
	switch {
	case err == nil:
		if err := verifyRun(run, expected); err != nil {
			return false, err
		}
		if run.GetDeletionTimestamp() != nil {
			return false, nil
		}
		uid := run.GetUID()
		mode := metav1.DeletePropagationForeground
		err := a.runs.Delete(ctx, name, metav1.DeleteOptions{
			PropagationPolicy: &mode,
			Preconditions:     &metav1.Preconditions{UID: &uid},
		})
		if err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("delete build run: %w", err)
		}
		return false, nil
	case !apierrors.IsNotFound(err):
		return false, fmt.Errorf("check deleted build run: %w", err)
	}

	// A local Pod uses emptyDir; deletion also releases its workspace.
	if expected.GetKind() == "Pod" {
		return true, nil
	}

	// Owner references still identify the workspace PVC after the run disappears.
	options := metav1.ListOptions{Limit: 100}
	for {
		list, err := a.pvcs.List(ctx, options)
		if err != nil {
			return false, fmt.Errorf("list workspace PVCs: %w", err)
		}
		for _, pvc := range list.Items {
			if ownedByRun(&pvc, name) {
				return false, nil
			}
		}
		options.Continue = list.GetContinue()
		if options.Continue == "" {
			return true, nil
		}
	}
}
