package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

func TestDeleteProjectKeepsOtherPathsAndLocalChanges(t *testing.T) {
	config, _ := repository(t)
	writer := newWriter(t, config)
	ctx := testContext(t)
	manifest := deployment(t, projectID, 1)
	if err := writer.Write(ctx, projectID, []generator.Manifest{manifest}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, config.LocalPath, "platform/config.yaml", "uncommitted local changes", 0644)
	if err := writer.DeleteProject(ctx, strings.ToUpper(projectID)); err != nil {
		t.Fatal(err)
	}
	path := "projects/" + projectID
	if got := git(t, config.RepoURL, "ls-tree", "main", "--", path); got != "" {
		t.Fatalf("remote still contains the project: %s", got)
	}
	if got := git(t, config.RepoURL, "diff-tree", "--no-commit-id", "--name-only", "-r", "main"); got != path+"/"+filename(t, manifest) {
		t.Fatalf("unexpected paths in removal commit: %s", got)
	}
	if got := git(t, config.RepoURL, "show", "main:projects/"+otherID+"/other.yaml"); got != "other project contents" {
		t.Fatalf("other project changed: %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(config.LocalPath, "platform/config.yaml")); err != nil || string(got) != "uncommitted local changes" {
		t.Fatalf("local checkout changed: %q (%v)", got, err)
	}
	head := git(t, config.RepoURL, "rev-parse", "main")
	if err := newWriter(t, config).DeleteProject(ctx, projectID); err != nil {
		t.Fatal(err)
	}
	if got := git(t, config.RepoURL, "rev-parse", "main"); got != head {
		t.Fatal("replay changed the remote branch")
	}
}

func TestDeleteProjectVerifiesRejectedPushAndCanRetry(t *testing.T) {
	config, _ := repository(t)
	writer, ctx := newWriter(t, config), testContext(t)
	if err := writer.Write(ctx, projectID, []generator.Manifest{deployment(t, projectID, 1)}); err != nil {
		t.Fatal(err)
	}
	hook := "hooks/pre-receive"
	writeFile(t, config.RepoURL, hook, "#!/bin/sh\necho secret-marker >&2\nexit 1\n", 0700)
	err := writer.DeleteProject(ctx, projectID)
	if err == nil || !strings.Contains(err.Error(), "удаление проекта из удалённого репозитория не подтверждено") ||
		strings.Contains(err.Error(), "secret-marker") {
		t.Fatalf("unexpected push result: %v", err)
	}
	if git(t, config.RepoURL, "ls-tree", "main", "--", "projects/"+projectID) == "" {
		t.Fatal("rejected push removed the project")
	}
	if err := os.Remove(filepath.Join(config.RepoURL, hook)); err != nil {
		t.Fatal(err)
	}
	if err := newWriter(t, config).DeleteProject(ctx, projectID); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteProjectRejectsTraversalAndSymlink(t *testing.T) {
	config, seed := repository(t)
	writer, ctx := newWriter(t, config), testContext(t)
	if err := writer.DeleteProject(ctx, "../"+otherID); err == nil {
		t.Fatal("accepted invalid project ID")
	}
	path := "projects/" + projectID
	if err := os.Symlink("../platform", filepath.Join(seed, path)); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", "--", path)
	git(t, seed, "commit", "-m", "Seed symlink")
	git(t, seed, "push", "origin", "main")
	if err := writer.DeleteProject(ctx, projectID); err == nil {
		t.Fatal("accepted a symlink in place of a project directory")
	}
}
