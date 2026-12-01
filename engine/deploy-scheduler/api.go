package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	deliveriesPath = "/internal/v1/scheduler/deliveries"
	deletionsPath  = "/internal/v1/scheduler/deletions"
	authorizePath  = "/api/internal/deployments/authorize/"
)

var uuidPattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

var cleanupSteps = [...]string{"gitops", "argocd", "namespace", "ghcr"}

type projectDeletion struct {
	ID             string   `json:"id"`
	Status         string   `json:"status"`
	Ready          bool     `json:"ready"`
	CompletedSteps []string `json:"completed_steps"`
}

func (d projectDeletion) valid() bool {
	n := len(d.CompletedSteps)
	if !uuidPattern.MatchString(d.ID) || d.CompletedSteps == nil || n > len(cleanupSteps) ||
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
		return nil, errors.New("Engine API did not return a deletion array")
	}
	seen := make(map[string]bool, len(items))
	for _, d := range items {
		if !d.valid() || d.Status != "deleting" || seen[d.ID] {
			return nil, errors.New("Engine API returned an invalid deletion")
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
		return result, errors.New("Engine API did not confirm the cleanup step")
	}
	return result, nil
}

type delivery struct {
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
	baseURL string
	token   string
	http    http.Client
}

func newAPIClient(baseURL, token string, timeout time.Duration) (*apiClient, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.User != nil || strings.ContainsAny(baseURL, "?#") {
		return nil, errors.New("API address must be HTTP or HTTPS without credentials, query or fragment")
	}
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r >= 127 }) {
		return nil, errors.New("API token must contain printable ASCII without spaces")
	}
	return &apiClient{baseURL: strings.TrimRight(baseURL, "/"), token: token, http: http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *apiClient) deliveries(ctx context.Context) ([]delivery, error) {
	var result []delivery
	if err := c.request(ctx, http.MethodGet, deliveriesPath, nil, &result, false); err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errors.New("Engine API did not return a delivery array")
	}
	publishing := false
	seen := make(map[string]bool, len(result))
	for _, d := range result {
		if !uuidPattern.MatchString(d.ID) || !uuidPattern.MatchString(d.ProjectID) || d.Attempts < 0 ||
			(d.Attempts > 0 && !uuidPattern.MatchString(d.AttemptID)) ||
			(d.Attempts == 0 && d.AttemptID != "") || seen[d.ID] {
			return nil, errors.New("Engine API returned an invalid delivery")
		}
		seen[d.ID] = true
		switch d.Status {
		case "pending":
		case "publishing":
			if publishing || d.Attempts == 0 {
				return nil, errors.New("invalid publishing delivery state")
			}
			publishing = true
		default:
			return nil, errors.New("Engine API returned an unexpected delivery status")
		}
	}
	return result, nil
}

func (c *apiClient) patch(ctx context.Context, d delivery, input deliveryPatch) (delivery, error) {
	var result delivery
	if err := c.request(ctx, http.MethodPatch, deliveriesPath+"/"+d.ID, input, &result, false); err != nil {
		return delivery{}, err
	}
	if result.ID != d.ID || result.ProjectID != d.ProjectID || result.SHA != d.SHA ||
		result.ConfigRevision != d.ConfigRevision {
		return delivery{}, errors.New("Engine API did not confirm delivery identity")
	}
	if input.Status == "publishing" && d.Status == "pending" && result.Status == "superseded" &&
		result.Attempts == d.Attempts && result.AttemptID == d.AttemptID {
		return result, nil
	}
	if result.Attempts != input.Attempt || result.AttemptID != input.AttemptID {
		return delivery{}, errors.New("Engine API did not confirm attempt identity")
	}
	switch input.Status {
	case "publishing":
		switch result.Status {
		case "publishing", "pending", "published", "superseded":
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
	return delivery{}, errors.New("Engine API did not confirm delivery status")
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
		err = errors.New("Django response must contain allowed")
	}
	return result, err
}

func (c *apiClient) request(ctx context.Context, method, path string, payload, dst any, strict bool) error {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return errors.New("could not encode API request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("could not construct API request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("API request failed or timed out")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API returned HTTP %d", resp.StatusCode)
	}
	maxSize := int64(32 << 20)
	if strict {
		maxSize = 64 << 10
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil || int64(len(data)) > maxSize {
		return errors.New("could not read API response")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if strict {
		decoder.DisallowUnknownFields()
	}
	if decoder.Decode(dst) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return errors.New("invalid API response")
	}
	return nil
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
