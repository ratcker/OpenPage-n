package engineapi

import (
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"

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
	Dockerfile string `json:"dockerfile"`
	Context    string `json:"context"`
	Port       *int   `json:"port"`
}

func normalizeConfig(c *projectConfig) error {
	if c == nil {
		return errors.New("укажите поле config")
	}
	if !validate.Hostname(c.Hostname) || ipv4Pattern.MatchString(c.Hostname) {
		return errors.New("укажите в config.hostname DNS-имя хоста из символов ASCII")
	}
	c.Hostname = strings.ToLower(c.Hostname)
	if len(c.Services) == 0 {
		return errors.New("в config.services укажите frontend или backend")
	}
	for name, service := range c.Services {
		if err := service.normalize(name); err != nil {
			return err
		}
		c.Services[name] = service
	}
	for name, value := range c.Env {
		if !envName.MatchString(name) || value == nil || strings.ContainsRune(*value, 0) {
			return errors.New("в config.env указана некорректная переменная")
		}
		if _, exists := c.Secrets[name]; exists {
			return errors.New("имена переменных в config.env и config.secrets не должны совпадать")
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

func (s *serviceConfig) normalize(name string) error {
	var defaultPort int
	switch name {
	case "frontend":
		defaultPort = 80
	case "backend":
		defaultPort = 8000
	default:
		return errors.New("в config.services допустимы только frontend и backend")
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
	if s.Port == nil {
		s.Port = &defaultPort
	} else if *s.Port < 1 || *s.Port > 65535 {
		return errors.New("порт сервиса должен быть в диапазоне от 1 до 65535")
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
