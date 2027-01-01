package deployscheduler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/ratcker/OpenPage-n/engine/internal/services"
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
		"config_snapshot":{"hostname":"demo.example.org","services":{"frontend":{"port":8080,"routes":["/"]},"backend":{"port":8000,"routes":["/api"]}},"env":{"LOG_LEVEL":"info"}},
		"status":"pending","is_current":true,"project_enabled":true
	}`), &d); err != nil {
		t.Fatal(err)
	}
	d.Images = map[string]string{
		"frontend": "ghcr.io/example/frontend@sha256:" + strings.Repeat("a", 64),
		"backend":  "ghcr.io/example/backend@sha256:" + strings.Repeat("b", 64),
	}
	setServiceIDs(d)
	return d
}

func setServiceIDs(d delivery) {
	for name, service := range d.Config.Services {
		service.ID = services.ID(d.ProjectID, name)
		d.Config.Services[name] = service
	}
}

func ciphertext() string {
	data := make([]byte, 2+256+16)
	data[0] = 1
	return base64.StdEncoding.EncodeToString(data)
}

func TestReleaseSpec(t *testing.T) {
	d := sampleDelivery(t)
	d.Config.PostgreSQL.Enabled = true
	svc := d.Config.Services["backend"]
	svc.DatabaseAccess = true
	d.Config.Services["backend"] = svc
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
		front.Resources != resources("100m", "128Mi", "250m", "256Mi") ||
		back.Resources != front.Resources ||
		len(spec.Routes) != 2 || spec.Routes[0].Path != "/api" || spec.Routes[0].Service != "backend" ||
		spec.Routes[1].Path != "/" || spec.Routes[1].Service != "frontend" {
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

func TestServiceRoutesAndDatabaseAccess(t *testing.T) {
	requireHelm(t)
	d := sampleDelivery(t)
	port := 8000
	d.Config.Services = map[string]serviceConfig{
		"api": {Port: &port, Routes: []string{"/api", "/auth"}},
		"bot": {DatabaseAccess: true},
	}
	setServiceIDs(d)
	d.Images = map[string]string{"api": d.Images["backend"], "bot": d.Images["frontend"]}
	d.Config.Secrets = map[string]string{"TOKEN": ciphertext()}
	if _, err := releaseSpec(d, nil); err == nil {
		t.Fatal("получен доступ к выключенной БД")
	}
	d.Config.PostgreSQL.Enabled = true
	db := &postgresSettings{Host: "postgresql", Port: 5432, Database: "app", User: "app", EncryptedPassword: ciphertext()}
	manifests, err := renderDelivery(context.Background(), testChart, d, db)
	if err != nil {
		t.Fatal(err)
	}
	local, err := localManifests(d.ProjectID, manifests)
	if err != nil {
		t.Fatal(err)
	}
	var routes, policies, deployments, endpoints int
	for _, obj := range local.objects {
		data, err := obj.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		raw := string(data)
		switch obj.GetKind() {
		case "Ingress":
			routes++
			if strings.Count(raw, `"name":"api"`) != 2 || !strings.Contains(raw, `"path":"/api"`) ||
				!strings.Contains(raw, `"path":"/auth"`) || strings.Contains(raw, `"path":"/"`) {
				t.Fatal("пути или имена сервисов в Ingress отличаются от конфигурации")
			}
		case "NetworkPolicy":
			policies++
			if obj.GetName() != "project-internal" && (obj.GetName() != "gateway-api" ||
				!strings.Contains(raw, `"port":8000`) || !strings.Contains(raw, `"app.kubernetes.io/name":"traefik"`)) {
				t.Fatal("неверная сетевая политика для Traefik")
			}
		case "Service":
			endpoints++
			if obj.GetName() != "api" && obj.GetName() != "postgresql" {
				t.Fatal("неожиданный сетевой сервис")
			}
		case "Deployment":
			deployments++
			bot := obj.GetLabels()["app.kubernetes.io/name"] == "bot"
			for _, variable := range []string{"DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DATABASE_URL"} {
				if strings.Contains(raw, `"name":"`+variable+`"`) != bot {
					t.Fatalf("неверный доступ к %s в %s", variable, obj.GetName())
				}
			}
			if strings.Contains(raw, "db-credentials") != bot || strings.Contains(raw, "containerPort") == bot ||
				!strings.Contains(raw, "runtime-secrets") || !strings.Contains(raw, "LOG_LEVEL") || strings.Contains(raw, db.EncryptedPassword) {
				t.Fatalf("неверная конфигурация %s", obj.GetName())
			}
		}
	}
	if routes != 1 || policies != 2 || deployments != 2 || endpoints != 2 {
		t.Fatal("неверный состав ресурсов релиза")
	}
}

func TestPrivateServiceAndWorker(t *testing.T) {
	requireHelm(t)
	d := sampleDelivery(t)
	port := 8080
	d.Config.Services = map[string]serviceConfig{"api": {Port: &port}, "worker": {}}
	setServiceIDs(d)
	d.Images = map[string]string{"api": d.Images["backend"], "worker": d.Images["frontend"]}
	for _, want := range []int{1, 0} {
		manifests, err := renderDelivery(context.Background(), testChart, d, nil)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, m := range manifests {
			if m.Kind == "HTTPRoute" || m.Kind == "NetworkPolicy" && m.Name != "project-internal" {
				t.Fatal("открыт публичный доступ к внутреннему сервису")
			}
			if m.Kind == "Service" {
				count++
				if m.Name != "api" {
					t.Fatalf("неожиданное имя Service: %s", m.Name)
				}
			}
		}
		if count != want {
			t.Fatalf("ожидалось %d Service, получено %d", want, count)
		}
		delete(d.Images, "api")
		delete(d.Config.Services, "api")
	}
}

func TestDatabaseAccessDoesNotDependOnName(t *testing.T) {
	db := &postgresSettings{Host: "postgresql", Port: 5432, Database: "app", User: "app", EncryptedPassword: ciphertext()}
	for _, selected := range [][]string{nil, {"frontend"}, {"frontend", "backend"}} {
		d := sampleDelivery(t)
		d.Config.PostgreSQL.Enabled = true
		for _, name := range selected {
			config := d.Config.Services[name]
			config.DatabaseAccess = true
			d.Config.Services[name] = config
		}
		spec, err := releaseSpec(d, db)
		if err != nil {
			t.Fatal(err)
		}
		for name, svc := range spec.Services {
			want := d.Config.Services[name].DatabaseAccess
			if svc.DatabaseAccess != want || (svc.Env["DB_HOST"] != "") != want || (svc.SecretEnv["DB_PASSWORD"].Name != "") != want {
				t.Fatalf("для сервиса %s ожидался доступ к БД: %t", name, want)
			}
		}
	}
}
