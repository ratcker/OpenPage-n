package deployscheduler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"

	"github.com/ratcker/OpenPage-n/engine/internal/services"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

const postgresImage = "docker.io/library/postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73"

type serviceConfig struct {
	ID             string   `json:"id"`
	Port           *int     `json:"port"`
	Routes         []string `json:"routes"`
	DatabaseAccess bool     `json:"database_access"`
}

type snapshot struct {
	Hostname   string                   `json:"hostname"`
	Services   map[string]serviceConfig `json:"services"`
	PostgreSQL struct {
		Enabled bool `json:"enabled"`
	} `json:"postgresql"`
	Env     map[string]string `json:"env"`
	Secrets map[string]string `json:"secrets"`
}

type postgresSettings struct {
	Host              string `json:"host"`
	Port              int    `json:"port"`
	Database          string `json:"database"`
	User              string `json:"user"`
	EncryptedPassword string `json:"encrypted_password"`
}

func releaseSpec(d delivery, db *postgresSettings) (generator.ReleaseSpec, error) {
	if !validate.UUID(d.ProjectID) || !validate.SHA(d.SHA) || d.ConfigRevision <= 0 {
		return generator.ReleaseSpec{}, errors.New("некорректная ревизия доставки")
	}
	if len(d.Config.Services) == 0 || len(d.Config.Services) > services.MaxCount || len(d.Config.Services) != len(d.Images) {
		return generator.ReleaseSpec{}, errors.New("список сервисов в конфигурации не совпадает со списком дайджестов образов")
	}
	if err := services.CheckEnvironment(d.Config.Env, d.Config.Secrets, d.Config.PostgreSQL.Enabled); err != nil {
		return generator.ReleaseSpec{}, err
	}
	spec := generator.ReleaseSpec{
		Project: generator.ProjectSpec{ID: d.ProjectID, Hostname: d.Config.Hostname, SourceSHA: d.SHA,
			ConfigRevision: strconv.FormatInt(d.ConfigRevision, 10)},
		Services:      map[string]generator.ServiceSpec{},
		Gateway:       generator.GatewaySpec{Name: "openpage-gateway", Namespace: "envoy-gateway-system"},
		SealedSecrets: map[string]generator.SealedSecretSpec{},
	}
	if len(d.Config.Secrets) > 0 {
		spec.SealedSecrets["runtime-secrets"] = generator.SealedSecretSpec{EncryptedData: maps.Clone(d.Config.Secrets)}
	}
	secretEnv := map[string]generator.SecretKeyRef{}
	for key := range d.Config.Secrets {
		secretEnv[key] = generator.SecretKeyRef{Name: "runtime-secrets", Key: key}
	}
	if d.Config.PostgreSQL.Enabled {
		if db == nil || db.Host != "postgresql" || db.Port != 5432 || db.Database != "app" ||
			db.User != "app" || db.EncryptedPassword == "" {
			return generator.ReleaseSpec{}, errors.New("настройки PostgreSQL из Django не соответствуют требованиям чарта")
		}
		ref := generator.SecretKeyRef{Name: "db-credentials", Key: "password"}
		spec.SealedSecrets[ref.Name] = generator.SealedSecretSpec{EncryptedData: map[string]string{ref.Key: db.EncryptedPassword}}
		spec.PostgreSQL = &generator.PostgreSQLSpec{
			Image: postgresImage, Database: db.Database, User: db.User, PasswordSecretKeyRef: ref,
			StorageSize: "2Gi", StorageClass: "longhorn", Resources: resources("100m", "128Mi", "500m", "512Mi"),
		}
	}

	for _, name := range services.Names(d.Config.Services) {
		config := d.Config.Services[name]
		if !services.ValidName(name) || config.ID != services.ID(d.ProjectID, name) {
			return generator.ReleaseSpec{}, errors.New("в снимке конфигурации неверное имя или идентификатор сервиса")
		}
		if !validate.ImageReference(d.Images[name]) {
			return generator.ReleaseSpec{}, fmt.Errorf("неверная ссылка на образ сервиса %s", name)
		}
		if err := services.CheckPort(config.Port, config.Routes); err != nil {
			return generator.ReleaseSpec{}, fmt.Errorf("сервис %s: %w", name, err)
		}
		service := generator.ServiceSpec{
			Image: d.Images[name], Replicas: 1, Port: config.Port,
			Resources: resources("100m", "128Mi", "250m", "256Mi"),
			Env:       map[string]string{}, SecretEnv: maps.Clone(secretEnv),
			DatabaseAccess: config.DatabaseAccess,
		}
		maps.Copy(service.Env, d.Config.Env)
		if config.DatabaseAccess {
			if spec.PostgreSQL == nil {
				return generator.ReleaseSpec{}, fmt.Errorf("сервису %s нужна БД, но PostgreSQL выключен", name)
			}
			service.Env["DB_HOST"] = db.Host
			service.Env["DB_PORT"] = strconv.Itoa(db.Port)
			service.Env["DB_NAME"] = db.Database
			service.Env["DB_USER"] = db.User
			service.SecretEnv["DB_PASSWORD"] = spec.PostgreSQL.PasswordSecretKeyRef
		}
		spec.Services[name] = service
		for _, path := range config.Routes {
			spec.Routes = append(spec.Routes, generator.RouteSpec{Path: path, Service: name})
		}
	}
	return spec, nil
}

func resources(cpuRequest, memoryRequest, cpuLimit, memoryLimit string) generator.Resources {
	return generator.Resources{
		Requests: generator.ResourceList{CPU: cpuRequest, Memory: memoryRequest},
		Limits:   generator.ResourceList{CPU: cpuLimit, Memory: memoryLimit},
	}
}

func renderDelivery(ctx context.Context, chart string, d delivery, db *postgresSettings) ([]generator.Manifest, error) {
	spec, err := releaseSpec(d, db)
	if err != nil {
		return nil, err
	}
	values, err := generator.BuildValues(spec)
	if err != nil {
		return nil, err
	}
	namespace := "openpage-" + d.ProjectID
	// Ошибки Helm могут содержать значения из конфигурации проекта.
	manifests, err := generator.Render(ctx, chart, namespace, namespace, values)
	if err != nil {
		return nil, errors.New("не удалось сформировать манифесты")
	}
	if len(manifests) == 0 {
		return nil, errors.New("чарт не сформировал ни одного манифеста")
	}
	return manifests, nil
}
