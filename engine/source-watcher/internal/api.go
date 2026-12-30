package watcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/apiclient"
)

const projectsPath = "/internal/v1/watcher/projects"

type project struct {
	ID               string  `json:"id"`
	RepoURL          string  `json:"repo_url"`
	ObservedSHA      *string `json:"observed_sha"`
	ObservedRevision *int64  `json:"observed_revision"`
}

type observation struct {
	PreviousSHA      *string `json:"previous_sha"`
	PreviousRevision int64   `json:"previous_revision"`
	SHA              string  `json:"sha"`
}

type Client struct {
	api *apiclient.Client
}

func NewClient(baseURL, token string) (*Client, error) {
	api, err := apiclient.New(baseURL, token, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("ENGINE_API_URL / ENGINE_WATCHER_TOKEN: %w", err)
	}
	return &Client{api: api}, nil
}

func (c *Client) projects(ctx context.Context) ([]project, error) {
	resp, err := c.request(ctx, http.MethodGet, projectsPath, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var projects []project
	if err := json.NewDecoder(resp.Body).Decode(&projects); err != nil || projects == nil {
		return nil, errors.New("Engine API вернул некорректный список проектов")
	}
	return projects, nil
}

func (c *Client) observe(ctx context.Context, p project, sha string) error {
	body := observation{
		PreviousSHA:      p.ObservedSHA,
		PreviousRevision: *p.ObservedRevision,
		SHA:              sha,
	}
	resp, err := c.request(ctx, http.MethodPost, projectsPath+"/"+url.PathEscape(p.ID)+"/observations", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		return errors.New("не удалось прочитать ответ Engine API на сообщение о ревизии")
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, payload any) (*http.Response, error) {
	resp, err := c.api.Do(ctx, method, path, payload, nil)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("истекло время ожидания ответа от Engine API")
		}
		return nil, errors.New("не удалось связаться с Engine API")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("Engine API вернул HTTP %d", resp.StatusCode)
	}
	return resp, nil
}
