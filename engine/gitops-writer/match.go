package gitopswriter

import (
	"bytes"
	"context"
	"os"
	"strings"

	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

// MatchesRemote сверяет весь каталог проекта с последним коммитом удалённой ветки.
func (w *Writer) MatchesRemote(ctx context.Context, projectID string, manifests []generator.Manifest) (bool, error) {
	projectID = strings.ToLower(projectID)
	files, err := projectFiles(projectID, manifests)
	if err != nil {
		return false, err
	}
	ref := "refs/heads/" + w.config.Branch
	if _, err := w.git(ctx, "", "check-ref-format", ref); err != nil {
		return false, err
	}
	dir, err := os.MkdirTemp("", "openpage-gitops-check-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	if _, err := w.git(ctx, dir, "clone", "--bare", "--no-local", "--no-tags", "--single-branch", "--depth=1",
		"--branch", w.config.Branch, "--", w.config.RepoURL, "."); err != nil {
		return false, err
	}
	tip, err := w.git(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return false, err
	}

	path := "projects/" + projectID
	entry, err := w.gitOutput(ctx, dir, "ls-tree", "-z", tip, "--", path)
	if err != nil {
		return false, err
	}
	if !bytes.HasPrefix(entry, []byte("040000 tree ")) {
		return false, nil
	}
	items, err := w.gitOutput(ctx, dir, "ls-tree", "-z", tip+":"+path)
	if err != nil {
		return false, err
	}
	entries := strings.Split(strings.TrimSuffix(string(items), "\x00"), "\x00")
	if len(entries) != len(files) {
		return false, nil
	}
	for _, item := range entries {
		header, name, _ := strings.Cut(item, "\t")
		hash, regular := strings.CutPrefix(header, "100644 blob ")
		expected, exists := files[name]
		if !regular || !exists {
			return false, nil
		}
		actual, err := w.gitOutput(ctx, dir, "cat-file", "blob", hash)
		if err != nil {
			return false, err
		}
		if string(actual) != expected {
			return false, nil
		}
	}
	return true, nil
}
