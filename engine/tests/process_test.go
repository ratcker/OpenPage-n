package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Сигнал посылаем отдельному процессу, когда он уже ждёт ответа Engine API.
// У планировщика одновременно работают очереди публикаций и удаления.
func TestWorkerShutdown(t *testing.T) {
	bin := t.TempDir()
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "../ci-adapter", "../deploy-scheduler", "../source-watcher")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build workers: %v\n%s", err, out)
	}
	for _, worker := range []string{"ci-adapter", "deploy-scheduler", "source-watcher"} {
		t.Run(worker, func(t *testing.T) {
			requests := make(chan string, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Header.Get("X-Request-ID")
				<-r.Context().Done()
			}))
			defer server.Close()
			dir := t.TempDir()
			kube := filepath.Join(dir, "kubeconfig")
			config := fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","clusters":[{"name":"test","cluster":{"server":%q}}],"contexts":[{"name":"test","context":{"cluster":"test","user":"test"}}],"current-context":"test","users":[{"name":"test","user":{}}]}`, server.URL)
			if err := os.WriteFile(kube, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, filepath.Join(bin, worker))
			cmd.Env = []string{
				"HOME=" + dir, "KUBECONFIG=" + kube, "SCHEDULER_LOCAL_KUBECONFIG=" + kube,
				"SCHEDULER_CHART_DIR=../charts/openpage-app", "SCHEDULER_STATE_DIR=" + dir,
				"ENGINE_API_URL=" + server.URL, "DJANGO_API_URL=" + server.URL,
				"ENGINE_CI_TOKEN=private-ci", "ENGINE_WATCHER_TOKEN=private-source",
				"ENGINE_SCHEDULER_TOKEN=private-engine", "DJANGO_SCHEDULER_TOKEN=private-django",
			}
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			count := 1
			if worker == "deploy-scheduler" {
				count = 2
			}
			seen := map[string]bool{}
			for range count {
				select {
				case id := <-requests:
					if len(id) != 32 || seen[id] {
						t.Errorf("missing or reused request ID %q", id)
					}
					seen[id] = true
				case err := <-exited:
					t.Fatalf("premature exit: %v %s", err, &output)
				}
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err := <-exited; err != nil {
				t.Fatalf("shutdown: %v %s", err, &output)
			}
			lines := strings.Split(strings.TrimSpace(output.String()), "\n")
			if len(lines) != 2 || strings.Contains(output.String(), "private-") {
				t.Fatalf("unexpected worker output: %s", &output)
			}
			for i, event := range []string{"process.starting", "process.stopped"} {
				var entry map[string]any
				if json.Unmarshal([]byte(lines[i]), &entry) != nil || entry["event"] != event || entry["component"] != worker {
					t.Fatalf("unexpected event: %s", lines[i])
				}
			}
		})
	}
}
