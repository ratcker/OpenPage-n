package tests

import (
	"testing"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

func TestRepositoryURL(t *testing.T) {
	for _, url := range []string{"https://example.org/project.git", "https://Example.org:443/team/project"} {
		if !validate.RepositoryURL(url) {
			t.Errorf("rejected %s", url)
		}
	}
	for _, url := range []string{"http://example.org/repo", "https://example.org/repo?", "https://example.org/repo#",
		"https://bad..example/repo", "https://example.org:8080/repo", "https://127.0.0.1/repo", "https://app.localhost/repo"} {
		if validate.RepositoryURL(url) {
			t.Errorf("accepted %s", url)
		}
	}
}
