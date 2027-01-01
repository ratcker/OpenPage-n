package engineapi

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ratcker/OpenPage-n/engine/internal/services"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

var (
	ipv4Pattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+){3}$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type projectConfig struct {
	Hostname   string                   `json:"hostname"`
	Services   map[string]serviceConfig `json:"services"`
	PostgreSQL struct {
		Enabled bool `json:"enabled"`
	} `json:"postgresql"`
	Env     map[string]*string `json:"env"`
	Secrets map[string]*string `json:"secrets"`
}

type serviceConfig struct {
	ID             string   `json:"id"`
	Routes         []string `json:"routes"`
	DatabaseAccess bool     `json:"database_access"`
	Dockerfile     string   `json:"dockerfile"`
	Context        string   `json:"context"`
	Port           *int     `json:"port"`
}

func normalizeConfig(projectID string, c *projectConfig) error {
	if c == nil {
		return errors.New("укажите поле config")
	}
	if !validate.Hostname(c.Hostname) || ipv4Pattern.MatchString(c.Hostname) {
		return errors.New("укажите в config.hostname DNS-имя хоста из символов ASCII")
	}
	c.Hostname = strings.ToLower(c.Hostname)
	if len(c.Services) == 0 || len(c.Services) > services.MaxCount {
		return fmt.Errorf("в config.services укажите от 1 до %d сервисов", services.MaxCount)
	}
	paths := services.RouteSet{}
	for _, name := range services.Names(c.Services) {
		service := c.Services[name]
		if !services.ValidName(name) {
			return errors.New("укажите незарезервированное имя сервиса до 63 символов из строчных латинских букв, цифр и дефисов с буквой в начале и без дефиса в конце")
		}
		if err := service.normalize(projectID, name, paths, c.PostgreSQL.Enabled); err != nil {
			return fmt.Errorf("сервис %s: %w", name, err)
		}
		c.Services[name] = service
	}
	if err := services.CheckEnvironment(c.Env, c.Secrets, c.PostgreSQL.Enabled); err != nil {
		return err
	}
	for name, value := range c.Env {
		if !envName.MatchString(name) || value == nil || strings.ContainsRune(*value, 0) {
			return errors.New("в config.env указана некорректная переменная")
		}
	}
	for name, value := range c.Secrets {
		if !envName.MatchString(name) || value == nil || strings.ContainsAny(*value, "\r\n") || !validate.SealedValue(*value) {
			return errors.New("в config.secrets укажите имена переменных и значения, зашифрованные с помощью Sealed Secrets")
		}
	}
	if c.Env == nil {
		c.Env = map[string]*string{}
	}
	if c.Secrets == nil {
		c.Secrets = map[string]*string{}
	}
	return nil
}

func (s *serviceConfig) normalize(projectID, name string, paths services.RouteSet, postgres bool) error {
	id := services.ID(projectID, name)
	if s.ID != "" && s.ID != id {
		return errors.New("идентификатор сервиса не соответствует проекту и имени")
	}
	s.ID = id
	if s.DatabaseAccess && !postgres {
		return errors.New("для доступа к БД включите PostgreSQL в проекте")
	}
	dockerfile := path.Clean(s.Dockerfile)
	if !repositoryPath(s.Dockerfile) || dockerfile == "." {
		return errors.New("укажите в dockerfile относительный путь к файлу внутри репозитория")
	}
	s.Dockerfile = dockerfile
	if s.Context == "" {
		s.Context = path.Dir(s.Dockerfile)
	} else if !repositoryPath(s.Context) {
		return errors.New("укажите в context относительный путь к каталогу внутри репозитория")
	}
	s.Context = path.Clean(s.Context)
	if err := services.CheckPort(s.Port, s.Routes); err != nil {
		return err
	}
	if s.Routes == nil {
		s.Routes = []string{}
	}
	for _, route := range s.Routes {
		if err := paths.Add(route); err != nil {
			return err
		}
	}
	return nil
}

func repositoryPath(value string) bool {
	if strings.TrimSpace(value) == "" || path.IsAbs(value) || strings.ContainsAny(value, "\\:") {
		return false
	}
	for _, c := range value {
		if c < 32 || c == 127 {
			return false
		}
	}
	return !slices.Contains(strings.Split(value, "/"), "..")
}
