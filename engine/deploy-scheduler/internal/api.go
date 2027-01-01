package deployscheduler

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/apiclient"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

const (
	deliveriesPath = "/internal/v1/scheduler/deliveries"
	deletionsPath  = "/internal/v1/scheduler/deletions"
	authorizePath  = "/api/internal/deployments/authorize/"
	reconcilePath  = "/api/internal/projects/reconcile-deletions/"
)

var cleanupSteps = [...]string{"gitops", "argocd", "namespace", "ghcr"}

type projectDeletion struct {
	ID             string   `json:"id"`
	Status         string   `json:"status"`
	Ready          bool     `json:"ready"`
	CompletedSteps []string `json:"completed_steps"`
	Services       []string `json:"services"`
}

func (d projectDeletion) valid() bool {
	n := len(d.CompletedSteps)
	if !validate.UUID(d.ID) || d.CompletedSteps == nil || n > len(cleanupSteps) ||
		!slices.Equal(d.CompletedSteps, cleanupSteps[:n]) {
		return false
	}
	return (d.Status == "deleting" && d.Ready && n < len(cleanupSteps)) ||
		(d.Status == "deleted" && !d.Ready && n == len(cleanupSteps))
}

func (c *apiClient) deletions(ctx context.Context) ([]projectDeletion, error) {
	var items []projectDeletion
	if err := c.request(ctx, http.MethodGet, deletionsPath, nil, &items, false); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("Engine API не вернул массив заявок на удаление")
	}
	seen := make(map[string]bool, len(items))
	for _, d := range items {
		if !d.valid() || d.Services == nil || d.Status != "deleting" || seen[d.ID] {
			return nil, errors.New("Engine API вернул некорректную заявку на удаление")
		}
		seen[d.ID] = true
	}
	return items, nil
}

func (c *apiClient) confirmCleanup(ctx context.Context, d projectDeletion, step string) (projectDeletion, error) {
	var result projectDeletion
	err := c.request(ctx, http.MethodPatch, deletionsPath+"/"+d.ID, map[string]string{"step": step}, &result, false)
	if err != nil {
		return result, err
	}
	if result.ID != d.ID || !result.valid() || !slices.Contains(result.CompletedSteps, step) {
		return result, errors.New("Engine API не подтвердил выполнение шага очистки")
	}
	return result, nil
}

type delivery struct {
	BuildID        string            `json:"build_id"`
	ID             string            `json:"id"`
	ProjectID      string            `json:"project_id"`
	SHA            string            `json:"sha"`
	ConfigRevision int64             `json:"config_revision"`
	Config         snapshot          `json:"config_snapshot"`
	Images         map[string]string `json:"image_digests"`
	Status         string            `json:"status"`
	Attempts       int64             `json:"attempts"`
	AttemptID      string            `json:"attempt_id"`
	IsCurrent      bool              `json:"is_current"`
	ProjectEnabled bool              `json:"project_enabled"`
}

type deliveryPatch struct {
	Status         string     `json:"status"`
	Attempt        int64      `json:"attempt"`
	AttemptID      string     `json:"attempt_id"`
	LastError      string     `json:"last_error,omitempty"`
	NextAttemptAt  *time.Time `json:"next_attempt_at,omitempty"`
	RequireCurrent bool       `json:"require_current,omitempty"`
}

type authorization struct {
	Allowed    *bool             `json:"allowed"`
	PostgreSQL *postgresSettings `json:"postgresql,omitempty"`
}

type apiClient struct {
	*apiclient.Client
}

func newAPIClient(baseURL, token string, timeout time.Duration) (*apiClient, error) {
	client, err := apiclient.New(baseURL, token, timeout)
	if err != nil {
		return nil, err
	}
	return &apiClient{client}, nil
}

func (c *apiClient) deliveries(ctx context.Context) ([]delivery, error) {
	var result []delivery
	if err := c.request(ctx, http.MethodGet, deliveriesPath, nil, &result, false); err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errors.New("Engine API не вернул массив доставок")
	}
	publishing := false
	seen := make(map[string]bool, len(result))
	for _, d := range result {
		if !validate.UUID(d.ID) || !validate.UUID(d.ProjectID) || (d.BuildID != "" && !validate.UUID(d.BuildID)) || d.Attempts < 0 ||
			(d.Attempts > 0 && !validate.UUID(d.AttemptID)) ||
			(d.Attempts == 0 && d.AttemptID != "") || seen[d.ID] {
			return nil, errors.New("Engine API вернул некорректные данные доставки")
		}
		seen[d.ID] = true
		switch d.Status {
		case "pending":
		case "publishing":
			if publishing || d.Attempts == 0 {
				return nil, errors.New("некорректные данные доставки в статусе publishing")
			}
			publishing = true
		default:
			return nil, errors.New("Engine API вернул неожиданный статус доставки")
		}
	}
	return result, nil
}

func (c *apiClient) patch(ctx context.Context, d delivery, input deliveryPatch) (delivery, error) {
	var result delivery
	if err := c.request(ctx, http.MethodPatch, deliveriesPath+"/"+d.ID, input, &result, false); err != nil {
		return delivery{}, err
	}
	if result.ID != d.ID || result.BuildID != d.BuildID || result.ProjectID != d.ProjectID || result.SHA != d.SHA ||
		result.ConfigRevision != d.ConfigRevision {
		return delivery{}, errors.New("Engine API не подтвердил идентификатор доставки")
	}
	if input.Status == "publishing" && d.Status == "pending" && result.Status == "superseded" &&
		result.Attempts == d.Attempts && result.AttemptID == d.AttemptID {
		return result, nil
	}
	if result.Attempts != input.Attempt || result.AttemptID != input.AttemptID {
		return delivery{}, errors.New("Engine API не подтвердил идентификатор попытки")
	}
	switch input.Status {
	case "publishing":
		switch result.Status {
		case "publishing", "pending", "published", "superseded", "review":
			return result, nil
		}
	case "pending":
		if result.Status == "pending" || result.Status == "superseded" {
			return result, nil
		}
	default:
		if result.Status == input.Status {
			return result, nil
		}
	}
	return delivery{}, errors.New("Engine API не подтвердил статус доставки")
}

func (c *apiClient) authorize(ctx context.Context, d delivery) (authorization, error) {
	var result authorization
	request := struct {
		ProjectID      string `json:"project_id"`
		SourceSHA      string `json:"source_sha"`
		ConfigRevision int64  `json:"config_revision"`
	}{d.ProjectID, d.SHA, d.ConfigRevision}
	err := c.request(ctx, http.MethodPost, authorizePath, request, &result, true)
	if err == nil && result.Allowed == nil {
		err = errors.New("в ответе Django отсутствует поле allowed")
	}
	return result, err
}

func (c *apiClient) request(ctx context.Context, method, path string, payload, dst any, strict bool) error {
	resp, err := c.Do(ctx, method, path, payload, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API вернул %w", apiclient.StatusError(resp.StatusCode))
	}
	maxSize := int64(32 << 20)
	if strict {
		maxSize = 64 << 10
	}
	return apiclient.ReadJSON(resp.Body, dst, maxSize, strict)
}

func newAttemptID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16]), nil
}
