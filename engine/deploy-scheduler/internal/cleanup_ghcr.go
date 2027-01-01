package deployscheduler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ratcker/OpenPage-n/engine/internal/apiclient"
	"github.com/ratcker/OpenPage-n/engine/internal/services"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

const (
	ghcrOrganization = "openpage-dot-rf"
	ghcrOrgPackages  = "/orgs/" + ghcrOrganization + "/packages"
)

type ghcrCleaner struct {
	api *apiClient
}

func (g ghcrCleaner) deletePackages(ctx context.Context, id string, names []string) error {
	if !validate.UUID(id) {
		return errors.New("некорректный UUID проекта")
	}
	for _, name := range names {
		if !services.ValidName(name) {
			return errors.New("некорректное имя сервиса для очистки образов")
		}
	}
	if err := g.checkAccess(ctx); err != nil {
		return err
	}
	for _, service := range names {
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
			return fmt.Errorf("при удалении пакета GitHub Packages вернул HTTP %d", resp.StatusCode)
		}
		exists, err = g.packageExists(ctx, name)
		if err != nil {
			return err
		}
		if exists {
			return errors.New("GitHub Packages не подтвердил удаление пакета")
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
		return fmt.Errorf("при проверке доступа GitHub Packages вернул HTTP %d", resp.StatusCode)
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
		return errors.New("токену GitHub Packages нужны права read:packages и delete:packages")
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
		return false, fmt.Errorf("при поиске пакета GitHub Packages вернул HTTP %d", resp.StatusCode)
	}
	var pkg struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Type  string `json:"package_type"`
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	if apiclient.ReadJSON(resp.Body, &pkg, 64<<10, false) != nil ||
		pkg.ID <= 0 || pkg.Name != name || pkg.Type != "container" ||
		!strings.EqualFold(pkg.Owner.Login, ghcrOrganization) {
		return false, errors.New("GitHub Packages не подтвердил владельца пакета")
	}
	return true, nil
}

func (g ghcrCleaner) request(ctx context.Context, method, path string) (*http.Response, error) {
	return g.api.Do(ctx, method, path, nil, http.Header{
		"Accept":               {"application/vnd.github+json"},
		"X-Github-Api-Version": {"2022-11-28"},
	})
}
