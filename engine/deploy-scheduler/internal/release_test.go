package deployscheduler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

const testChart = "../../charts/openpage-app"

func sampleDelivery(t *testing.T) delivery {
	t.Helper()
	var d delivery
	if err := json.Unmarshal([]byte(`{
		"id":"b67a7810-ccbc-4ed0-85d5-bd89b10d3bc8",
		"build_id":"2a27af28-fc7c-4c94-b3fd-4c2070ce9060",
		"project_id":"0812951a-c377-4045-8c09-83595bd5222d",
		"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","config_revision":4,
		"config_snapshot":{"hostname":"demo.example.org","services":{"frontend":{"port":8080},"backend":{"port":8000}},"env":{"LOG_LEVEL":"info"}},
		"status":"pending","is_current":true,"project_enabled":true
	}`), &d); err != nil {
		t.Fatal(err)
	}
	d.Images = map[string]string{
		"frontend": "ghcr.io/example/frontend@sha256:" + strings.Repeat("a", 64),
		"backend":  "ghcr.io/example/backend@sha256:" + strings.Repeat("b", 64),
	}
	return d
}

func ciphertext() string {
	data := make([]byte, 2+256+16)
	data[0] = 1
	return base64.StdEncoding.EncodeToString(data)
}

func TestReleaseSpec(t *testing.T) {
	d := sampleDelivery(t)
	d.Config.PostgreSQL.Enabled = true
	d.Config.Secrets = map[string]string{"API_TOKEN": ciphertext()}
	db := &postgresSettings{Host: "postgresql", Port: 5432, Database: "app", User: "app", EncryptedPassword: ciphertext()}
	spec, err := releaseSpec(d, db)
	if err != nil {
		t.Fatal(err)
	}
	front, back := spec.Services["frontend"], spec.Services["backend"]
	dbRef := generator.SecretKeyRef{Name: "db-credentials", Key: "password"}
	if spec.Project.ID != d.ProjectID || spec.Project.SourceSHA != d.SHA || spec.Project.ConfigRevision != "4" ||
		spec.Project.Hostname != d.Config.Hostname ||
		spec.Gateway != (generator.GatewaySpec{Name: "openpage-gateway", Namespace: "envoy-gateway-system"}) ||
		front.Image != d.Images["frontend"] || back.Image != d.Images["backend"] ||
		front.Replicas != 1 || *front.Port != 8080 || back.Replicas != 1 || *back.Port != 8000 ||
		front.Resources != resources("100m", "64Mi", "250m", "128Mi") ||
		back.Resources != resources("200m", "128Mi", "500m", "256Mi") ||
		len(spec.Routes) != 2 || spec.Routes[0].Path != "/" || spec.Routes[0].Service != "frontend" ||
		spec.Routes[1].Path != "/api" || spec.Routes[1].Service != "backend" {
		t.Fatalf("unexpected release mapping: %+v", spec.Project)
	}
	for _, svc := range []generator.ServiceSpec{front, back} {
		if svc.Env["LOG_LEVEL"] != "info" || svc.SecretEnv["API_TOKEN"] != (generator.SecretKeyRef{Name: "runtime-secrets", Key: "API_TOKEN"}) {
			t.Fatal("common runtime configuration was not copied")
		}
	}
	if back.Env["DB_HOST"] != "postgresql" || back.Env["DB_PORT"] != "5432" || back.Env["DB_NAME"] != "app" ||
		back.Env["DB_USER"] != "app" || back.SecretEnv["DB_PASSWORD"] != dbRef || front.SecretEnv["DB_PASSWORD"].Name != "" ||
		spec.PostgreSQL.PasswordSecretKeyRef != dbRef || spec.PostgreSQL.Image != postgresImage ||
		spec.PostgreSQL.StorageSize != "2Gi" || spec.PostgreSQL.StorageClass != "longhorn" ||
		spec.PostgreSQL.Resources != resources("100m", "128Mi", "500m", "512Mi") ||
		spec.SealedSecrets["db-credentials"].EncryptedData["password"] != db.EncryptedPassword {
		t.Fatal("PostgreSQL configuration does not match the chart")
	}
	if _, ok := d.Config.Env["DB_HOST"]; ok {
		t.Fatal("modified the source snapshot")
	}

	requireHelm(t)
	manifests, err := renderDelivery(context.Background(), testChart, d, db)
	if err != nil {
		t.Fatal(err)
	}
	foundRoute, foundDBSecret := false, false
	for _, manifest := range manifests {
		if manifest.Kind == "HTTPRoute" {
			foundRoute = strings.Contains(manifest.Content, "value: \"/api\"") && !strings.Contains(manifest.Content, "URLRewrite")
		}
		if manifest.Kind == "SealedSecret" && manifest.Name == "db-credentials" {
			foundDBSecret = manifest.Namespace == "openpage-"+d.ProjectID
		}
	}
	if !foundRoute || !foundDBSecret {
		t.Fatal("missing HTTPRoute or strict-scope database secret")
	}
}

func TestDatabaseURLReservedOnlyWithPostgreSQL(t *testing.T) {
	db := &postgresSettings{Host: "postgresql", Port: 5432, Database: "app", User: "app", EncryptedPassword: ciphertext()}
	for _, source := range []string{"env", "secrets"} {
		t.Run(source, func(t *testing.T) {
			d := sampleDelivery(t)
			if source == "env" {
				d.Config.Env["DATABASE_URL"] = "postgresql://db.example.org/app"
			} else {
				d.Config.Secrets = map[string]string{"DATABASE_URL": ciphertext()}
			}
			if _, err := releaseSpec(d, nil); err != nil {
				t.Fatal(err)
			}
			d.Config.PostgreSQL.Enabled = true
			if _, err := releaseSpec(d, db); err == nil {
				t.Fatal("accepted runtime collision with DATABASE_URL")
			}
		})
	}
}

func TestReleaseRejectsIncompatibleConfig(t *testing.T) {
	d := sampleDelivery(t)
	d.Config.PostgreSQL.Enabled = true
	db := &postgresSettings{Host: "postgresql", Port: 5432, Database: "app", User: "app", EncryptedPassword: ciphertext()}
	if _, err := releaseSpec(d, nil); err == nil {
		t.Fatal("accepted missing Django PostgreSQL configuration")
	}
	d.Config.Env["DB_HOST"] = "override"
	if _, err := releaseSpec(d, db); err == nil {
		t.Fatal("accepted runtime collision with DB_HOST")
	}
	delete(d.Config.Env, "DB_HOST")
	db.Host = "external"
	if _, err := releaseSpec(d, db); err == nil {
		t.Fatal("accepted PostgreSQL settings outside the chart")
	}
	d.Config.PostgreSQL.Enabled = false
	d.Images["frontend"] = "ghcr.io/example/frontend:latest"
	if _, err := releaseSpec(d, nil); err == nil {
		t.Fatal("accepted a mutable image reference")
	}
}

func requireHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required")
	}
}
