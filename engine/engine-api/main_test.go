package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheckUsesConfiguredPortWithoutCredentials(t *testing.T) {
	t.Setenv("ENGINE_WATCHER_TOKEN", "private-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/readyz" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected probe request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	for _, host := range []string{"127.0.0.1", "0.0.0.0", ""} {
		t.Setenv("ENGINE_HTTP_ADDR", net.JoinHostPort(host, port))
		if !healthy(httpAddress()) {
			t.Fatalf("probe failed on %q", host)
		}
	}
}

func TestHealthcheckRejectsRedirectsAndErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			http.Redirect(w, r, "/livez", http.StatusFound)
		}
	}))
	defer server.Close()
	if healthy(server.Listener.Addr().String()) || healthy("invalid") {
		t.Fatal("accepted a redirect or invalid address")
	}
}
