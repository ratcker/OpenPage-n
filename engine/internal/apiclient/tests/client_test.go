package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/apiclient"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

func TestRejectInvalidCredentialsAndEndpoints(t *testing.T) {
	for _, url := range []string{"file:///tmp/api", "https://", "https://user@api", "https://api?query", "https://api#fragment"} {
		if _, err := apiclient.New(url, "token", time.Second); err == nil {
			t.Errorf("accepted URL %q", url)
		}
	}
	for _, token := range []string{"", "a b", "a\n", "á"} {
		if _, err := apiclient.New("https://api", token, time.Second); err == nil {
			t.Error("accepted invalid token")
		}
	}
}

func TestReadJSON(t *testing.T) {
	for _, tc := range []struct {
		body       string
		limit      int64
		strict, ok bool
	}{
		{"{}", 2, true, true},
		{"{} ", 2, false, false},
		{"{}{}", 4, false, false},
		{`{"extra":1}`, 20, false, true},
		{`{"extra":1}`, 20, true, false},
	} {
		err := apiclient.ReadJSON(strings.NewReader(tc.body), &struct{}{}, tc.limit, tc.strict)
		if (err == nil) != tc.ok {
			t.Errorf("ReadJSON(%+v): %v", tc, err)
		}
	}
}

func TestClientPropagatesRequestID(t *testing.T) {
	const id = "61828ff3-5d35-4e49-8681-6f99a14c4ef8"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Values("X-Request-ID"); len(got) != 1 || got[0] != id {
			t.Errorf("unexpected request IDs: %v", got)
		}
	}))
	defer server.Close()
	client, err := apiclient.New(server.URL, "token", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx := logging.WithRequest(context.Background(), id)
	headers := make(http.Header)
	headers.Set("X-Request-ID", "private-value")
	resp, err := client.Do(ctx, "POST", "/test", nil, headers)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if headers.Get("X-Request-ID") != "private-value" || headers.Get("Authorization") != "" {
		t.Fatal("client changed headers supplied by caller")
	}
}
