package ciadapter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/buildlog"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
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
		_ = a.reconcile(ctx)
	}, interval)
}

func (a adapter) reconcile(ctx context.Context) (err error) {
	ctx = logging.WithRequest(ctx, "")
	a.logger = a.logger.With("request_id", logging.RequestID(ctx))
	// К моменту ошибки уже известны сборка и попытка, даже если API не подтвердил PATCH.
	defer func() {
		if err != nil && ctx.Err() == nil {
			a.logger.Warn("Не удалось обновить сборку, повторим при следующем опросе", "event", "build.retry", "error", err)
		}
	}()
	b, err := a.engine.nextBuild(ctx)
	if err != nil || b == nil {
		return err
	}
	a.logger = a.logger.With("project_id", b.ProjectID, "build_id", b.ID, "attempt", b.Attempt)
	for _, service := range serviceOrder {
		if _, enabled := b.Config.Services[service]; !enabled {
			continue
		}
		if b.Cleanup[service] {
			if b.FailedService == "" && b.ImageDigests[service] == "" {
				return fmt.Errorf("в сборке %s отмечена очистка сервиса %s без сохранённого результата", b.ID, service)
			}
			continue
		}
		if b.FailedService != "" && b.PipelineRuns[service] == "" {
			continue
		}
		done, err := a.reconcileService(ctx, b, service)
		if err != nil {
			return fmt.Errorf("сборка %s, сервис %s: %w", b.ID, service, err)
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
	if status == "failed" {
		a.logger.Warn("Сборка завершилась с ошибкой", "event", "build.failed", "status", status,
			"service", b.FailedService, "kind", b.Diagnostics[b.FailedService].Kind())
	} else {
		a.logger.Info("Сборка завершена", "event", "build.succeeded", "status", status, "sha", b.SHA)
	}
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
	a.logger = a.logger.With("service", service, "run", name)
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
			return false, errors.New("ресурсы сборки удаляются до сохранения результата")
		}
		patch, done, err := a.buildResult(run, b, service)
		if err != nil || !done {
			return false, err
		}
		if a.diagnostics != nil {
			log := a.diagnostics.collect(ctx, run, patch.FailedService != "")
			patch.Diagnostics = map[string]buildlog.Log{service: log}
		}
		// Удаляем Pod или PipelineRun только после того, как API подтвердит запись результата.
		if err := a.engine.patch(ctx, b, patch); err != nil {
			return false, err
		}
		if patch.ImageDigests[service] != "" {
			a.logger.Info("Engine сохранил ссылку на образ", "event", "build.image_saved")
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
			a.logger.Warn("Некорректный результат сборки образа", "event", "build.invalid_result", "error", err)
			patch.FailedService = service
		} else {
			patch.ImageDigests = map[string]string{service: ref}
		}
	case "False":
		patch.FailedService = service
	default:
		return buildPatch{}, false, nil
	}
	return patch, true, nil
}

// Текст ответа Kubernetes может содержать фрагменты спецификации Pod.
func kubeError(operation string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return fmt.Errorf("%s: Kubernetes вернул HTTP %d", operation, status.Status().Code)
	}
	return fmt.Errorf("%s: не удалось выполнить запрос к API Kubernetes", operation)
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
		if err == nil {
			a.logger.Info("Сборка сервиса запущена", "event", "build.service_started", "resource", expected.GetKind())
		} else if apierrors.IsAlreadyExists(err) {
			run, err = a.runs.Get(ctx, name, metav1.GetOptions{})
		}
	}
	if err != nil {
		return nil, kubeError("получение или создание задания сборки", err)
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
			return false, kubeError("удаление задания сборки", err)
		}
		return false, nil
	case !apierrors.IsNotFound(err):
		return false, kubeError("проверка удаления задания сборки", err)
	}

	// Локальная сборка использует emptyDir, который удаляется вместе с Pod.
	if expected.GetKind() == "Pod" {
		return true, nil
	}

	// После удаления PipelineRun его PVC ещё можно найти по ссылке на владельца.
	options := metav1.ListOptions{Limit: 100}
	for {
		list, err := a.pvcs.List(ctx, options)
		if err != nil {
			return false, kubeError("получение списка PVC рабочей области", err)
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
