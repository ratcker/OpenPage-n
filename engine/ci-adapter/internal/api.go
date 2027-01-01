package ciadapter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/apiclient"
	"github.com/ratcker/OpenPage-n/engine/internal/buildlog"
	"github.com/ratcker/OpenPage-n/engine/internal/services"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

const buildsPath = "/internal/v1/ci/builds"

type serviceConfig struct {
	Dockerfile string `json:"dockerfile"`
	Context    string `json:"context"`
}

type build struct {
	Attempt int `json:"attempt"`
	buildState
	localRegistry string
	ProjectID     string `json:"project_id"`
	RepoURL       string `json:"repo_url"`
	SHA           string `json:"sha"`
	Config        struct {
		Services map[string]serviceConfig `json:"services"`
	} `json:"config_snapshot"`
}

type buildState struct {
	Diagnostics   map[string]buildlog.Log `json:"diagnostics,omitempty"`
	ID            string                  `json:"id"`
	Status        string                  `json:"status"`
	PipelineRuns  map[string]string       `json:"pipeline_runs"`
	ImageDigests  map[string]string       `json:"image_digests"`
	Cleanup       map[string]bool         `json:"pipeline_run_cleanup"`
	FailedService string                  `json:"failed_service"`
}

type buildPatch struct {
	Diagnostics   map[string]buildlog.Log `json:"diagnostics,omitempty"`
	Status        string                  `json:"status,omitempty"`
	PipelineRuns  map[string]string       `json:"pipeline_runs,omitempty"`
	ImageDigests  map[string]string       `json:"image_digests,omitempty"`
	Cleanup       map[string]bool         `json:"pipeline_run_cleanup,omitempty"`
	FailedService string                  `json:"failed_service,omitempty"`
}

type engineClient struct {
	localRegistry string
	api           *apiclient.Client
}

func newEngineClient(baseURL, token string, timeout time.Duration) (*engineClient, error) {
	api, err := apiclient.New(baseURL, token, timeout)
	if err != nil {
		return nil, fmt.Errorf("ENGINE_API_URL / ENGINE_CI_TOKEN: %w", err)
	}
	return &engineClient{api: api}, nil
}

func (c *engineClient) nextBuild(ctx context.Context) (*build, error) {
	var b build
	found, err := c.request(ctx, http.MethodGet, buildsPath+"/running", nil, &b)
	if err != nil {
		return nil, err
	}
	if !found {
		found, err = c.request(ctx, http.MethodPost, buildsPath+"/claim", nil, &b)
		if err != nil || !found {
			return nil, err
		}
	}
	b.localRegistry = c.localRegistry
	return &b, b.validate()
}

func (c *engineClient) patch(ctx context.Context, b *build, patch buildPatch) error {
	var state buildState
	found, err := c.request(ctx, http.MethodPatch, buildsPath+"/"+b.ID, patch, &state)
	if err != nil {
		return err
	}
	status := patch.Status
	if status == "" {
		status = "running"
	}
	if !found || state.ID != b.ID || state.Status != status ||
		state.PipelineRuns == nil || state.ImageDigests == nil || state.Cleanup == nil ||
		!containsEntries(state.PipelineRuns, patch.PipelineRuns) ||
		!containsEntries(state.ImageDigests, patch.ImageDigests) ||
		!containsEntries(state.Cleanup, patch.Cleanup) ||
		(patch.FailedService != "" && state.FailedService != patch.FailedService) {
		return errors.New("Engine API не подтвердил обновление сборки")
	}
	for service, log := range patch.Diagnostics {
		if !reflect.DeepEqual(state.Diagnostics[service], log) {
			return errors.New("Engine API не подтвердил сохранение диагностики")
		}
	}
	b.buildState = state
	return nil
}

func containsEntries[V comparable](actual, expected map[string]V) bool {
	for key, value := range expected {
		if got, exists := actual[key]; !exists || got != value {
			return false
		}
	}
	return true
}

func (c *engineClient) request(ctx context.Context, method, path string, payload, dst any) (bool, error) {
	resp, err := c.api.Do(ctx, method, path, payload, nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return false, nil
	case http.StatusOK:
		if err := apiclient.ReadJSON(resp.Body, dst, 64<<10, false); err != nil {
			return false, err
		}
		return true, nil
	default:
		return false, fmt.Errorf("Engine API в ответ на %s вернул %w", method, apiclient.StatusError(resp.StatusCode))
	}
}

func (b *build) repository(service string) string {
	if b.localRegistry != "" {
		return b.localRegistry + "/openpage/" + b.ProjectID + "-" + service
	}
	return imageRepository(b.ProjectID, service)
}

func (b *build) validate() error {
	if !validate.UUID(b.ID) || !validate.UUID(b.ProjectID) ||
		!validate.SHA(b.SHA) || b.Status != "running" ||
		b.PipelineRuns == nil || b.ImageDigests == nil || b.Cleanup == nil {
		return errors.New("Engine API вернул некорректные данные о выполняемой сборке")
	}
	if !validate.RepositoryURL(b.RepoURL) || len(b.Config.Services) == 0 || len(b.Config.Services) > services.MaxCount {
		return errors.New("неверный адрес репозитория или снимок конфигурации сервисов")
	}
	for service, config := range b.Config.Services {
		if !services.ValidName(service) || config.Dockerfile == "" || config.Context == "" {
			return errors.New("в снимке конфигурации сборки указан некорректный сервис")
		}
	}
	for service, name := range b.PipelineRuns {
		if _, ok := b.Config.Services[service]; !ok || name != runName(b.ID, service) {
			return fmt.Errorf("имя PipelineRun для сборки %s не соответствует правилам адаптера", b.ID)
		}
	}
	for service := range b.Cleanup {
		if b.PipelineRuns[service] == "" {
			return errors.New("в данных об очистке указан незарегистрированный PipelineRun")
		}
	}
	for service, ref := range b.ImageDigests {
		if b.PipelineRuns[service] == "" || !validImageReference(ref, b.repository(service)) {
			return errors.New("сохранена некорректная ссылка на образ")
		}
	}
	if b.FailedService != "" && (b.PipelineRuns[b.FailedService] == "" || b.ImageDigests[b.FailedService] != "") {
		return errors.New("сохранено некорректное значение failed_service")
	}
	return nil
}
