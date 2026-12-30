package tests

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

func captureRequests(t *testing.T) *bytes.Buffer {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var out bytes.Buffer
	t.Setenv("ENGINE_LOG_LEVEL", "info")
	logging.Setup("engine-api", &out)
	return &out
}

func TestReadinessRecoversWhileLivenessStaysAvailable(t *testing.T) {
	db, _ := testDB(t)
	db.SetMaxOpenConns(1)
	h := testHandler(db)
	logs := captureRequests(t)
	check := func(path string, want int) {
		t.Helper()
		resp := request(h, "GET", path, "", "")
		expectStatus(t, resp, want)
		if resp.Body.Len() != 0 || resp.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("health response must be empty and uncached")
		}
	}
	check("/readyz", 200)
	// Занимаем единственное соединение. Обе пробы должны иметь независимый исход.
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	check("/livez", 200)
	start := time.Now()
	check("/readyz", 503)
	if time.Since(start) > 4*time.Second {
		t.Fatal("readiness exceeded its deadline")
	}
	check("/livez", 200)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	check("/readyz", 200)
	if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), "database_timeout") {
		t.Fatalf("unexpected probe log: %s", logs)
	}
}

func TestDatabaseErrorLogsOnlySafeContext(t *testing.T) {
	db, _ := testDB(t)
	h := testHandler(db)
	logs := captureRequests(t)
	// Ошибка возникает в тестовой схеме уже после успешной аутентификации запроса.
	deliverySQL(t, db, `CREATE FUNCTION refuse_registration() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'sensitive database detail'; END $$`)
	deliverySQL(t, db, `CREATE TRIGGER refuse BEFORE INSERT ON projects
		FOR EACH ROW EXECUTE FUNCTION refuse_registration()`)
	res := postProject(h, projectID, repoURL, true)
	expectStatus(t, res, 500)
	var body map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || len(body) != 1 || body["error"] != "не удалось выполнить запрос к базе данных" {
		t.Fatal("ожидалось безопасное сообщение об ошибке базы данных")
	}
	var entry map[string]any
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["event"] != "http.request" || entry["error"] != "postgres" || entry["sqlstate"] != "P0001" ||
		entry["project_id"] != projectID || entry["request_id"] != res.Header().Get("X-Request-ID") {
		t.Fatalf("missing safe diagnostics: %v", entry)
	}
	for _, secret := range []string{"sensitive", repoURL, platformTestToken} {
		if strings.Contains(logs.String()+res.Body.String(), secret) {
			t.Fatal("sensitive data in HTTP response or request log")
		}
	}
}

func TestRequestIDHeader(t *testing.T) {
	h := testHandler(nil)
	logs := captureRequests(t)
	for _, id := range []string{firstAttemptID, strings.Repeat("a", 32), "private-token", ""} {
		req := httptest.NewRequest("GET", listPath+"?private-query", nil)
		req.Header.Set("X-Request-ID", id)
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		expectStatus(t, resp, 401)
		got := resp.Header().Get("X-Request-ID")
		if id == "" || id == "private-token" {
			if len(got) != 32 {
				t.Fatal("expected a generated request ID")
			}
		} else if got != id {
			t.Fatal("request ID changed")
		}
		if !strings.Contains(logs.String(), got) || strings.Contains(logs.String(), "private") {
			t.Fatal("invalid log correlation")
		}
		logs.Reset()
	}
}

func TestReadinessWithStalledPostgresHandshake(t *testing.T) {
	// Сокет открыт, но PostgreSQL не отвечает даже на первый пакет.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	db, err := sql.Open("postgres", "postgres://test@"+listener.Addr().String()+"/test?sslmode=disable&connect_timeout=4")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := testHandler(db)
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		req := httptest.NewRequest("GET", "/readyz", nil).WithContext(ctx)
		resp := httptest.NewRecorder()
		start := time.Now()
		h.ServeHTTP(resp, req)
		cancel()
		expectStatus(t, resp, 503)
		if time.Since(start) > time.Second {
			t.Fatal("probe waited for socket timeout")
		}
	}
	if n := db.Stats().OpenConnections; n != 1 {
		t.Fatalf("expected one outstanding connection, got %d", n)
	}
	expectStatus(t, request(h, "GET", "/livez", "", ""), 200)
}
