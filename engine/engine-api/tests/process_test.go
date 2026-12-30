package tests

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEngineStartsWithoutDatabaseAndStopsOnSignal(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine-api")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", binary, "..").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Env = []string{
		"ENGINE_HTTP_ADDR=127.0.0.1:0", "ENGINE_DATABASE_URL=postgres://test:private-password@/engine?host=" + dir + "&sslmode=disable",
		"ENGINE_PLATFORM_TOKEN=private-platform", "ENGINE_WATCHER_TOKEN=private-watcher",
		"ENGINE_CI_TOKEN=private-ci", "ENGINE_SCHEDULER_TOKEN=private-scheduler",
	}
	output, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	reader := bufio.NewReader(output)
	line, err := reader.ReadString('\n')
	var start struct{ Addr string }
	if err != nil || json.Unmarshal([]byte(line), &start) != nil || !strings.HasPrefix(start.Addr, "127.0.0.1:") {
		t.Fatalf("could not start API: %v", err)
	}
	client := http.Client{Timeout: 4 * time.Second}
	for path, status := range map[string]int{"/livez": 200, "/readyz": 503} {
		resp, err := client.Get(fmt.Sprintf("http://%s%s", start.Addr, path))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Errorf("%s: got %d", path, resp.StatusCode)
		}
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil || cmd.Wait() != nil || !strings.Contains(string(rest), "process.stopped") {
		t.Fatal("API did not shut down cleanly")
	}
	if strings.Contains(line+string(rest), "private-") {
		t.Fatal("credentials in API logs")
	}
}
