package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lib/pq"

	"github.com/ratcker/OpenPage-n/engine/engine-api/internal"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "-healthcheck" {
		if !healthy(httpAddress()) {
			os.Exit(1)
		}
		return
	}

	logging.Setup("engine-api", os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("Ошибка Engine API", "event", "process.failed", "error", err)
		os.Exit(1)
	}
	slog.Info("Engine API остановлен", "event", "process.stopped")
}

func run(ctx context.Context) error {
	dsn := os.Getenv("ENGINE_DATABASE_URL")
	platformToken := os.Getenv("ENGINE_PLATFORM_TOKEN")
	watcherToken := os.Getenv("ENGINE_WATCHER_TOKEN")
	ciToken := os.Getenv("ENGINE_CI_TOKEN")
	schedulerToken := os.Getenv("ENGINE_SCHEDULER_TOKEN")
	if dsn == "" || !validDistinctTokens(platformToken, watcherToken, ciToken, schedulerToken) {
		return errors.New("задайте ENGINE_DATABASE_URL и разные токены ENGINE_PLATFORM_TOKEN, ENGINE_WATCHER_TOKEN, ENGINE_CI_TOKEN и ENGINE_SCHEDULER_TOKEN")
	}
	addr := httpAddress()

	// Ограничиваем в том числе рукопожатие PostgreSQL. Параметр из DSN имеет приоритет.
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		var err error
		dsn, err = pq.ParseURL(dsn)
		if err != nil {
			return errors.New("некорректная конфигурация PostgreSQL")
		}
	}
	db, err := sql.Open("postgres", "connect_timeout=2 "+dsn)
	if err != nil {
		return errors.New("некорректная конфигурация PostgreSQL")
	}
	defer db.Close()
	// Пока PostgreSQL недоступен, процесс остаётся живым, но /readyz возвращает 503.
	docsSetting := os.Getenv("ENGINE_DOCS_ENABLED")
	docsEnabled := docsSetting == "" || docsSetting == "true"
	server := &http.Server{
		Addr:              addr,
		Handler:           engineapi.NewHandler(db, platformToken, watcherToken, ciToken, schedulerToken, docsEnabled),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return errors.New("не удалось открыть адрес из ENGINE_HTTP_ADDR для приёма соединений")
	}
	done := make(chan error, 1)
	slog.Info("Запуск Engine API", "event", "process.starting", "addr", listener.Addr().String())
	go func() {
		done <- server.Serve(listener)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
		return err
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func httpAddress() string {
	if addr := os.Getenv("ENGINE_HTTP_ADDR"); addr != "" {
		return addr
	}
	return "127.0.0.1:4444"
}

func healthy(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	// Адрес прослушивания всех интерфейсов заменяем локальным адресом того же семейства.
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	client := http.Client{
		Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/readyz")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func validToken(token string) bool {
	for _, char := range token {
		if char <= ' ' || char >= 127 {
			return false
		}
	}
	return token != ""
}

func validDistinctTokens(tokens ...string) bool {
	seen := make(map[string]bool, len(tokens))
	for _, token := range tokens {
		if !validToken(token) || seen[token] {
			return false
		}
		seen[token] = true
	}
	return true
}
