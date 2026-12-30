package tests

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ratcker/OpenPage-n/engine/ci-adapter/internal"
)

func TestRunRejectsMissingKubeconfig(t *testing.T) {
	t.Setenv("ENGINE_API_URL", "http://engine-api:4444")
	t.Setenv("ENGINE_CI_TOKEN", "test-ci")
	t.Setenv("CI_LOCAL_REGISTRY", "")

	path := filepath.Join(t.TempDir(), "missing")
	err := ciadapter.Run(path, time.Second, time.Second, time.Second)
	if err == nil || err.Error() != "не удалось загрузить конфигурацию Kubernetes" {
		t.Fatalf("неожиданный результат запуска: %v", err)
	}
}
