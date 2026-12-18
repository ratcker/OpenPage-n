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
		return errors.New("config is required")
	}
	if !validate.Hostname(c.Hostname) || ipv4Pattern.MatchString(c.Hostname) {
		return errors.New("config.hostname must be an ASCII DNS hostname")
	}
	c.Hostname = strings.ToLower(c.Hostname)
	if len(c.Services) == 0 {
		return errors.New("config.services must contain frontend or backend")
	}
	for name, service := range c.Services {
		if err := service.normalize(name); err != nil {
			return err
		}
		c.Services[name] = service
	}
	for name, value := range c.Env {
		if !envName.MatchString(name) || value == nil || strings.ContainsRune(*value, 0) {
			return errors.New("config.env contains an invalid variable")
		}
		if _, exists := c.Secrets[name]; exists {
			return errors.New("config.env and config.secrets cannot share variable names")
		}
	}
	for name, value := range c.Secrets {
		if !envName.MatchString(name) || value == nil || strings.ContainsAny(*value, "\r\n") || !validate.SealedValue(*value) {
			return errors.New("config.secrets must contain named Sealed Secrets ciphertexts")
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
		return errors.New("config.services must contain only frontend and backend")
	}
	dockerfile := path.Clean(s.Dockerfile)
	if !repositoryPath(s.Dockerfile) || dockerfile == "." {
		return errors.New("dockerfile must be a relative file path inside the repository")
	}
	s.Dockerfile = dockerfile
	if s.Context == "" {
		s.Context = path.Dir(s.Dockerfile)
	} else if !repositoryPath(s.Context) {
		return errors.New("context must be a relative directory path inside the repository")
	}
	s.Context = path.Clean(s.Context)
	if s.Port == nil {
		s.Port = &defaultPort
	} else if *s.Port < 1 || *s.Port > 65535 {
		return errors.New("service port must be between 1 and 65535")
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
