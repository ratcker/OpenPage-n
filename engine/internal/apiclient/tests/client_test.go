package tests

import (
	"strings"
	"testing"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/apiclient"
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
