package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const buildsPath = "/internal/v1/ci/builds"

var (
	uuidPattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	shaPattern  = regexp.MustCompile("^([0-9a-f]{40}|[0-9a-f]{64})$")
)

type serviceConfig struct {
	Dockerfile string `json:"dockerfile"`
	Context    string `json:"context"`
}

type build struct {
	buildState
	ProjectID string `json:"project_id"`
	RepoURL   string `json:"repo_url"`
	SHA       string `json:"sha"`
	Config    struct {
		Services map[string]serviceConfig `json:"services"`
	} `json:"config_snapshot"`
}

type buildState struct {
	ID            string            `json:"id"`
	Status        string            `json:"status"`
	PipelineRuns  map[string]string `json:"pipeline_runs"`
	ImageDigests  map[string]string `json:"image_digests"`
	Cleanup       map[string]bool   `json:"pipeline_run_cleanup"`
	FailedService string            `json:"failed_service"`
}

type buildPatch struct {
	Status        string            `json:"status,omitempty"`
	PipelineRuns  map[string]string `json:"pipeline_runs,omitempty"`
	ImageDigests  map[string]string `json:"image_digests,omitempty"`
	Cleanup       map[string]bool   `json:"pipeline_run_cleanup,omitempty"`
	FailedService string            `json:"failed_service,omitempty"`
}

type engineClient struct {
	baseURL string
	token   string
	http    http.Client
}

func newEngineClient(baseURL, token string, timeout time.Duration) (*engineClient, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.User != nil || strings.ContainsAny(baseURL, "?#") {
		return nil, errors.New("ENGINE_API_URL must be an HTTP or HTTPS URL without credentials, query or fragment")
	}
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r >= 127 }) {
		return nil, errors.New("ENGINE_CI_TOKEN must contain printable ASCII without spaces")
	}
	return &engineClient{baseURL: strings.TrimRight(baseURL, "/"), token: token,
		http: http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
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
	return &b, b.validate()
}

func (c *engineClient) patch(ctx context.Context, b *build, patch buildPatch) error {
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	var state buildState
	found, err := c.request(ctx, http.MethodPatch, buildsPath+"/"+b.ID, data, &state)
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
		return errors.New("Engine API did not confirm the build update")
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

func (c *engineClient) request(ctx context.Context, method, path string, body []byte, dst any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("could not construct Engine API request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return false, errors.New("Engine API request timed out")
		}
		return false, errors.New("could not reach Engine API")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return false, nil
	case http.StatusOK:
		const limit = 64 << 10
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || len(data) > limit || json.Unmarshal(data, dst) != nil {
			return false, errors.New("invalid Engine API response")
		}
		return true, nil
	default:
		return false, fmt.Errorf("Engine API %s returned HTTP %d", method, resp.StatusCode)
	}
}

func (b *build) validate() error {
	if !uuidPattern.MatchString(b.ID) || !uuidPattern.MatchString(b.ProjectID) ||
		!shaPattern.MatchString(b.SHA) || b.Status != "running" ||
		b.PipelineRuns == nil || b.ImageDigests == nil || b.Cleanup == nil {
		return errors.New("invalid running build from Engine API")
	}
	repo, err := url.Parse(b.RepoURL)
	if err != nil || repo.Scheme != "https" || repo.Hostname() == "" || repo.User != nil ||
		repo.Path == "" || strings.ContainsAny(b.RepoURL, "?#") || len(b.Config.Services) == 0 {
		return errors.New("invalid repository or service snapshot")
	}
	for service, config := range b.Config.Services {
		if (service != "frontend" && service != "backend") || config.Dockerfile == "" || config.Context == "" {
			return errors.New("invalid service in build snapshot")
		}
	}
	for service, name := range b.PipelineRuns {
		if _, ok := b.Config.Services[service]; !ok || name != runName(b.ID, service) {
			return fmt.Errorf("build %s has a PipelineRun outside the adapter naming contract", b.ID)
		}
	}
	for service := range b.Cleanup {
		if b.PipelineRuns[service] == "" {
			return errors.New("cleanup state refers to an unregistered PipelineRun")
		}
	}
	for service, ref := range b.ImageDigests {
		if b.PipelineRuns[service] == "" || !validImageReference(ref, imageRepository(b.ProjectID, service)) {
			return errors.New("invalid stored image reference")
		}
	}
	if b.FailedService != "" && (b.PipelineRuns[b.FailedService] == "" || b.ImageDigests[b.FailedService] != "") {
		return errors.New("invalid stored failed_service")
	}
	return nil
}
