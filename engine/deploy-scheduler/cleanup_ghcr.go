package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	ghcrOrganization = "openpage-dot-rf"
	ghcrOrgPackages  = "/orgs/" + ghcrOrganization + "/packages"
)

type ghcrCleaner struct {
	api *apiClient
}

func (g ghcrCleaner) deletePackages(ctx context.Context, id string) error {
	if !uuidPattern.MatchString(id) {
		return errors.New("invalid project UUID")
	}
	if err := g.checkAccess(ctx); err != nil {
		return err
	}
	for _, service := range [...]string{"frontend", "backend"} {
		name := id + "-" + service
		exists, err := g.packageExists(ctx, name)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		resp, err := g.request(ctx, http.MethodDelete, ghcrOrgPackages+"/container/"+name)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
			return fmt.Errorf("GitHub Packages delete returned HTTP %d", resp.StatusCode)
		}
		exists, err = g.packageExists(ctx, name)
		if err != nil {
			return err
		}
		if exists {
			return errors.New("GitHub Packages did not confirm removal")
		}
	}
	return nil
}

func (g ghcrCleaner) checkAccess(ctx context.Context) error {
	resp, err := g.request(ctx, http.MethodGet, ghcrOrgPackages+"?package_type=container&per_page=1")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub Packages access check returned HTTP %d", resp.StatusCode)
	}
	var read, deleteScope bool
	for _, scope := range strings.Split(resp.Header.Get("X-OAuth-Scopes"), ",") {
		switch strings.TrimSpace(scope) {
		case "read:packages":
			read = true
		case "delete:packages":
			deleteScope = true
		}
	}
	if !read || !deleteScope {
		return errors.New("GitHub Packages token must have read:packages and delete:packages")
	}
	return nil
}

func (g ghcrCleaner) packageExists(ctx context.Context, name string) (bool, error) {
	resp, err := g.request(ctx, http.MethodGet, ghcrOrgPackages+"/container/"+name)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("GitHub Packages lookup returned HTTP %d", resp.StatusCode)
	}
	var pkg struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Type  string `json:"package_type"`
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &pkg) != nil ||
		pkg.ID <= 0 || pkg.Name != name || pkg.Type != "container" ||
		!strings.EqualFold(pkg.Owner.Login, ghcrOrganization) {
		return false, errors.New("GitHub Packages did not confirm package ownership")
	}
	return true, nil
}

func (g ghcrCleaner) request(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, g.api.baseURL+path, nil)
	if err != nil {
		return nil, errors.New("could not construct GitHub Packages request")
	}
	req.Header.Set("Authorization", "Bearer "+g.api.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := g.api.http.Do(req)
	if err != nil {
		return nil, errors.New("GitHub Packages request failed or timed out")
	}
	return resp, nil
}
