package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"

	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

const postgresImage = "docker.io/library/postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73"

var (
	shaPattern   = regexp.MustCompile("^([0-9a-f]{40}|[0-9a-f]{64})$")
	imagePattern = regexp.MustCompile(`^((([a-zA-Z0-9-]+\.)+[a-zA-Z0-9-]+|localhost)(:[0-9]+)?|[a-zA-Z0-9-]+:[0-9]+|\[[0-9a-fA-F:]+\](:[0-9]+)?)(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)+(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})?@(sha256:[0-9a-f]{64}|sha384:[0-9a-f]{96}|sha512:[0-9a-f]{128})$`)
)

type snapshot struct {
	Hostname string `json:"hostname"`
	Services map[string]struct {
		Port int `json:"port"`
	} `json:"services"`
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
	if !uuidPattern.MatchString(d.ProjectID) || !shaPattern.MatchString(d.SHA) || d.ConfigRevision <= 0 {
		return generator.ReleaseSpec{}, errors.New("invalid delivery revision")
	}
	if len(d.Config.Services) == 0 || len(d.Config.Services) != len(d.Images) {
		return generator.ReleaseSpec{}, errors.New("configured services do not match image digests")
	}
	if _, exists := d.Config.Env["DB_PASSWORD"]; exists {
		return generator.ReleaseSpec{}, errors.New("DB_PASSWORD must be a secret")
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
	for _, service := range []struct {
		name, route string
		resources   generator.Resources
	}{
		{"frontend", "/", resources("100m", "64Mi", "250m", "128Mi")},
		{"backend", "/api", resources("200m", "128Mi", "500m", "256Mi")},
	} {
		config, exists := d.Config.Services[service.name]
		if !exists {
			continue
		}
		image := d.Images[service.name]
		if config.Port < 1 || config.Port > 65535 || !imagePattern.MatchString(image) {
			return generator.ReleaseSpec{}, fmt.Errorf("invalid port or image reference for %s", service.name)
		}
		env := map[string]string{}
		maps.Copy(env, d.Config.Env)
		secretEnv := map[string]generator.SecretKeyRef{}
		for key := range d.Config.Secrets {
			if _, exists := env[key]; exists {
				return generator.ReleaseSpec{}, errors.New("runtime env and secrets contain a duplicate name")
			}
			secretEnv[key] = generator.SecretKeyRef{Name: "runtime-secrets", Key: key}
		}
		spec.Services[service.name] = generator.ServiceSpec{Image: image, Replicas: 1, Port: &config.Port,
			Resources: service.resources, Env: env, SecretEnv: secretEnv}
		spec.Routes = append(spec.Routes, generator.RouteSpec{Path: service.route, Service: service.name})
	}
	if len(spec.Services) != len(d.Config.Services) {
		return generator.ReleaseSpec{}, errors.New("snapshot contains an unsupported service")
	}
	if !d.Config.PostgreSQL.Enabled {
		return spec, nil
	}

	if db == nil || db.Host != "postgresql" || db.Port != 5432 || db.Database != "app" ||
		db.User != "app" || db.EncryptedPassword == "" {
		return generator.ReleaseSpec{}, errors.New("Django PostgreSQL settings do not match the chart contract")
	}
	for _, key := range []string{"DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		_, env := d.Config.Env[key]
		_, secret := d.Config.Secrets[key]
		if env || secret {
			return generator.ReleaseSpec{}, errors.New("runtime config contains a reserved PostgreSQL variable")
		}
	}
	ref := generator.SecretKeyRef{Name: "db-credentials", Key: "password"}
	spec.SealedSecrets[ref.Name] = generator.SealedSecretSpec{EncryptedData: map[string]string{ref.Key: db.EncryptedPassword}}
	spec.PostgreSQL = &generator.PostgreSQLSpec{
		Image: postgresImage, Database: db.Database, User: db.User, PasswordSecretKeyRef: ref,
		StorageSize: "2Gi", StorageClass: "longhorn", Resources: resources("100m", "128Mi", "500m", "512Mi"),
	}
	if backend, exists := spec.Services["backend"]; exists {
		backend.Env["DB_HOST"] = db.Host
		backend.Env["DB_PORT"] = strconv.Itoa(db.Port)
		backend.Env["DB_NAME"] = db.Database
		backend.Env["DB_USER"] = db.User
		backend.SecretEnv["DB_PASSWORD"] = ref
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
	// Helm errors can contain parts of the input values.
	manifests, err := generator.Render(ctx, chart, namespace, namespace, values)
	if err != nil {
		return nil, errors.New("manifest rendering failed")
	}
	if len(manifests) == 0 {
		return nil, errors.New("chart rendered no manifests")
	}
	return manifests, nil
}
