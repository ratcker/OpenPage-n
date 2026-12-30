package tests

import (
	"testing"
	"time"

	"github.com/ratcker/OpenPage-n/engine/deploy-scheduler/internal"
)

func TestRunRejectsSharedToken(t *testing.T) {
	t.Setenv("ENGINE_SCHEDULER_TOKEN", "test-shared")
	t.Setenv("DJANGO_SCHEDULER_TOKEN", "test-shared")

	err := deployscheduler.Run(time.Second, time.Second, time.Second, time.Second)
	if err == nil || err.Error() != "задайте разные значения ENGINE_SCHEDULER_TOKEN и DJANGO_SCHEDULER_TOKEN" {
		t.Fatalf("неожиданный результат запуска: %v", err)
	}
}
