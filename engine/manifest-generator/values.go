package manifestgenerator

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ratcker/OpenPage-n/engine/internal/services"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
	"gopkg.in/yaml.v3"
)

type ReleaseSpec struct {
	Project       ProjectSpec                 `yaml:"project"`
	Services      map[string]ServiceSpec      `yaml:"services"`
	Routes        []RouteSpec                 `yaml:"routes"`
	Gateway       GatewaySpec                 `yaml:"gateway"`
	PostgreSQL    *PostgreSQLSpec             `yaml:"postgresql,omitempty"`
	SealedSecrets map[string]SealedSecretSpec `yaml:"sealedSecrets,omitempty"`
}

type ProjectSpec struct {
	ID             string `yaml:"id"`
	Hostname       string `yaml:"hostname"`
	SourceSHA      string `yaml:"sourceSHA"`
	ConfigRevision string `yaml:"configRevision"`
}

type ServiceSpec struct {
	DatabaseAccess bool                    `yaml:"databaseAccess,omitempty"`
	Image          string                  `yaml:"image"`
	Replicas       int                     `yaml:"replicas"`
	Port           *int                    `yaml:"port,omitempty"`
	Resources      Resources               `yaml:"resources"`
	Env            map[string]string       `yaml:"env,omitempty"`
	SecretEnv      map[string]SecretKeyRef `yaml:"secretEnv,omitempty"`
	ReadinessProbe *ReadinessProbe         `yaml:"readinessProbe,omitempty"`
}

type PostgreSQLSpec struct {
	Image                string       `yaml:"image"`
	Database             string       `yaml:"database"`
	User                 string       `yaml:"user"`
	PasswordSecretKeyRef SecretKeyRef `yaml:"passwordSecretKeyRef"`
	StorageSize          string       `yaml:"storageSize"`
	StorageClass         string       `yaml:"storageClass"`
	Resources            Resources    `yaml:"resources"`
}

type SealedSecretSpec struct {
	EncryptedData map[string]string `yaml:"encryptedData"`
}

type SecretKeyRef struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

type Resources struct {
	Requests ResourceList `yaml:"requests"`
	Limits   ResourceList `yaml:"limits"`
}

type ResourceList struct {
	CPU    string `yaml:"cpu"`
	Memory string `yaml:"memory"`
}

type RouteSpec struct {
	Path    string `yaml:"path"`
	Service string `yaml:"service"`
}

type GatewaySpec struct {
	Name      string `yaml:"name,omitempty"`
	Namespace string `yaml:"namespace,omitempty"`
}

type ReadinessProbe struct {
	HTTPGet             *HTTPGetProbe   `yaml:"httpGet,omitempty"`
	TCPSocket           *TCPSocketProbe `yaml:"tcpSocket,omitempty"`
	GRPC                *GRPCProbe      `yaml:"grpc,omitempty"`
	Exec                *ExecProbe      `yaml:"exec,omitempty"`
	InitialDelaySeconds *int            `yaml:"initialDelaySeconds,omitempty"`
	PeriodSeconds       *int            `yaml:"periodSeconds,omitempty"`
	TimeoutSeconds      *int            `yaml:"timeoutSeconds,omitempty"`
	FailureThreshold    *int            `yaml:"failureThreshold,omitempty"`
	SuccessThreshold    *int            `yaml:"successThreshold,omitempty"`
}

type HTTPGetProbe struct {
	Port        int          `yaml:"port"`
	Path        string       `yaml:"path,omitempty"`
	Scheme      string       `yaml:"scheme,omitempty"`
	HTTPHeaders []HTTPHeader `yaml:"httpHeaders,omitempty"`
}

type HTTPHeader struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
}

type TCPSocketProbe struct {
	Port int `yaml:"port"`
}

type GRPCProbe struct {
	Port    int    `yaml:"port"`
	Service string `yaml:"service,omitempty"`
}

type ExecProbe struct {
	Command []string `yaml:"command"`
}

// BuildValues проверяет обязательные данные релиза и кодирует его как Helm values.
func BuildValues(spec ReleaseSpec) ([]byte, error) {
	switch {
	case strings.TrimSpace(spec.Project.ID) == "":
		return nil, errors.New("укажите project.id")
	case strings.TrimSpace(spec.Project.Hostname) == "":
		return nil, errors.New("укажите project.hostname")
	case strings.TrimSpace(spec.Project.SourceSHA) == "":
		return nil, errors.New("укажите project.sourceSHA")
	case strings.TrimSpace(spec.Project.ConfigRevision) == "":
		return nil, errors.New("укажите project.configRevision")
	case len(spec.Services) == 0:
		return nil, errors.New("укажите хотя бы один сервис")
	case len(spec.Services) > services.MaxCount:
		return nil, fmt.Errorf("в проекте допустимо не более %d сервисов", services.MaxCount)
	}
	for _, name := range services.Names(spec.Services) {
		service := spec.Services[name]
		if err := services.CheckPort(service.Port, nil); err != nil {
			return nil, err
		}
		switch {
		case !services.ValidName(name):
			return nil, errors.New("укажите корректное имя сервиса")
		case service.DatabaseAccess && spec.PostgreSQL == nil:
			return nil, errors.New("для доступа к БД укажите настройки PostgreSQL")
		case strings.TrimSpace(service.Image) == "":
			return nil, errors.New("укажите образ сервиса")
		case strings.TrimSpace(service.Resources.Requests.CPU) == "" || strings.TrimSpace(service.Resources.Requests.Memory) == "":
			return nil, errors.New("в requests сервиса укажите cpu и memory")
		case strings.TrimSpace(service.Resources.Limits.CPU) == "" || strings.TrimSpace(service.Resources.Limits.Memory) == "":
			return nil, errors.New("в limits сервиса укажите cpu и memory")
		}
	}
	paths := services.RouteSet{}
	for i, route := range spec.Routes {
		if strings.TrimSpace(route.Path) == "" || strings.TrimSpace(route.Service) == "" {
			return nil, fmt.Errorf("для маршрута %d укажите path и service", i+1)
		}
		if spec.Services[route.Service].Port == nil {
			return nil, fmt.Errorf("для маршрута %d укажите существующий сервис с портом", i+1)
		}
		if err := paths.Add(route.Path); err != nil {
			return nil, fmt.Errorf("маршрут %d: %w", i+1, err)
		}
	}
	if len(spec.Routes) != 0 && (strings.TrimSpace(spec.Gateway.Name) == "" || strings.TrimSpace(spec.Gateway.Namespace) == "") {
		return nil, errors.New("при наличии маршрутов укажите gateway.name и gateway.namespace")
	}
	for _, secret := range spec.SealedSecrets {
		if len(secret.EncryptedData) == 0 {
			return nil, errors.New("в SealedSecret укажите encryptedData")
		}
		for _, value := range secret.EncryptedData {
			if !validate.SealedValue(value) {
				return nil, errors.New("ожидалось значение, зашифрованное с помощью Sealed Secrets")
			}
		}
	}

	return yaml.Marshal(spec)
}
