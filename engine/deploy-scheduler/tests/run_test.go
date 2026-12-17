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
	if err == nil || err.Error() != "set distinct ENGINE_SCHEDULER_TOKEN and DJANGO_SCHEDULER_TOKEN" {
		t.Fatalf("unexpected startup result: %v", err)
	}
}
