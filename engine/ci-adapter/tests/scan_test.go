package tests

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Exercise the actual entrypoint. A fake OCI source makes partial downloads,
// policy failures and the passage of time deterministic, without internet.
func TestDatabaseCache(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
set -eu
case " $* " in
 *" --download-db-only "*)
    echo download >> "$DB_CACHE/trace"
    mkdir -p "$3/db"
    echo partial > "$3/db/trivy.db"
    if test "$MODE" = offline; then echo 'connection reset' >&2; exit 1; fi
    if test "$MODE" = broken; then exit 0; fi
    now=$(date -u +%FT%TZ)
    echo '{"UpdatedAt":"'"$now"'","DownloadedAt":"'"$now"'","NextUpdate":"2099-01-01T00:00:00Z"}' > "$3/db/metadata.json"
    echo ok > "$3/db/trivy.db";;
 *" --severity CRITICAL --exit-code 42 "*)
    if test "$MODE" = blocked; then exit 42; fi;;
 *" image "*)
    test "$(cat "$3/db/trivy.db")" = ok
    echo "$*" >> "$DB_CACHE/scans";;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "trivy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(mode string, want int, marker string) {
		t.Helper()
		cmd := exec.Command("sh", "../internal/scan.sh")
		cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "DB_CACHE=" + dir, "WORKSPACE_PATH=" + dir, "MODE=" + mode}
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want || !strings.Contains(string(out), marker) {
			t.Errorf("%s: %v %s", mode, err, out)
		}
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	run("offline", 1, "database unavailable")
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); run("ok", 0, "scan passed") }()
	}
	wg.Wait()
	if strings.Count(read("trace"), "download") != 2 || strings.Count(read("scans"), "--skip-db-update --cache-backend memory") != 4 {
		t.Fatal("expected one initial failure, one refresh and four fresh scans")
	}
	run("blocked", 42, "policy denied")
	active := strings.TrimSpace(read("current"))
	expire := func(age time.Duration) {
		dir := filepath.Join(dir, active)
		now := time.Now().UTC()
		when := now.Add(-age).Format(time.RFC3339)
		raw := fmt.Sprintf(`{"UpdatedAt":"%s","NextUpdate":"%s","DownloadedAt":"%s"}`, when, now.Add(-time.Hour).Format(time.RFC3339), when)
		if err := os.WriteFile(filepath.Join(dir, "db/metadata.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", "sha256sum db/metadata.json db/trivy.db > checksums")
		cmd.Dir = dir
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
	expire(8 * time.Hour)
	run("offline", 0, "database fallback")
	run("broken", 0, "database fallback")
	if strings.TrimSpace(read("current")) != active || read(active+"/db/trivy.db") != "ok\n" {
		t.Fatal("failed download replaced active DB")
	}
	expire(37 * time.Hour)
	run("offline", 1, "database unavailable")
	run("ok", 0, "database refreshed")
	if strings.TrimSpace(read("current")) == active {
		t.Fatal("replacement not published")
	}
}
