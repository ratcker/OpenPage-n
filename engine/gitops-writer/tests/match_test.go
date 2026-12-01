package tests

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ratcker/OpenPage-n/engine/gitops-writer"
	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

func TestMatchesRemoteReadOnly(t *testing.T) {
	config, expected := readOnlyRepository(t)
	ctx := testContext(t)
	writer := newWriter(t, config)
	head := git(t, config.RepoURL, "rev-parse", "main")
	if ok, err := writer.MatchesRemote(ctx, strings.ToUpper(projectID), expected); err != nil || !ok {
		t.Fatalf("expected remote match, got %t, %v", ok, err)
	}
	if _, err := os.Stat(config.LocalPath); !os.IsNotExist(err) {
		t.Fatalf("read check created a checkout: %v", err)
	}
	if ok, err := writer.MatchesRemote(ctx, otherID, []generator.Manifest{deployment(t, otherID, 1)}); err != nil || ok {
		t.Fatalf("missing project: got %t, %v", ok, err)
	}
	if ok, err := writer.MatchesRemote(ctx, projectID, expected[:1]); err != nil || ok {
		t.Fatalf("unexpected additional remote file: got %t, %v", ok, err)
	}
	trimmed := []generator.Manifest{manifest(t, strings.TrimSuffix(expected[0].Content, "\n")), expected[1]}
	if ok, err := writer.MatchesRemote(ctx, projectID, trimmed); err != nil || ok {
		t.Fatalf("trailing newline mismatch: got %t, %v", ok, err)
	}
	duplicate := append([]generator.Manifest{expected[0]}, expected...)
	if _, err := writer.MatchesRemote(ctx, projectID, duplicate); err == nil {
		t.Fatal("expected duplicate filenames to be rejected")
	}
	if got := git(t, config.RepoURL, "rev-parse", "main"); got != head {
		t.Fatal("verification changed the branch")
	}
	if err := os.Rename(config.RepoURL, config.RepoURL+".offline"); err != nil {
		t.Fatal(err)
	}
	if ok, err := writer.MatchesRemote(ctx, projectID, expected); err == nil || ok {
		t.Fatalf("missing remote returned %t, %v", ok, err)
	}
}

func TestWriterPreservesInterruptedCheckout(t *testing.T) {
	for _, dirty := range []bool{true, false} {
		name := "local commit"
		if dirty {
			name = "dirty checkout"
		}
		t.Run(name, func(t *testing.T) {
			config, expected := readOnlyRepository(t)
			git(t, filepath.Dir(config.LocalPath), "clone", "--no-local", config.RepoURL, config.LocalPath)
			base := git(t, config.LocalPath, "rev-parse", "HEAD")
			local := base
			if dirty {
				writeFile(t, config.LocalPath, "other-user-file", "keep this\n", 0600)
				writeFile(t, config.LocalPath, "projects/"+projectID+"/"+filename(t, expected[0]), "interrupted write\n", 0644)
			} else {
				tree := git(t, config.LocalPath, "rev-parse", "HEAD^{tree}")
				local = fixtureCommit(t, config.LocalPath, tree, base)
				git(t, config.LocalPath, "update-ref", "refs/heads/main", local)
			}
			before := git(t, config.LocalPath, "status", "--porcelain")
			w := newWriter(t, config)
			ok, err := w.MatchesRemote(context.Background(), projectID, expected)
			if err != nil || !ok {
				t.Fatalf("remote match from interrupted writer: %t, %v", ok, err)
			}
			// A no-op publication still needs to recover from the unusable checkout.
			if err := w.Write(testContext(t), projectID, expected); err != nil {
				t.Fatal(err)
			}
			if got := git(t, config.LocalPath, "rev-parse", "HEAD"); got != local {
				t.Fatal("local commit was lost")
			}
			if got := git(t, config.LocalPath, "status", "--porcelain"); got != before {
				t.Fatal("local working tree was changed")
			}
			if dirty {
				data, err := os.ReadFile(filepath.Join(config.LocalPath, "other-user-file"))
				if err != nil || string(data) != "keep this\n" {
					t.Fatal("user file was lost")
				}
			}
			if got := git(t, config.RepoURL, "rev-parse", "main"); got != base {
				t.Fatal("no-op publication changed the branch")
			}
		})
	}
}

// Build Git objects in a temporary fixture without invoking commit or push.
func readOnlyRepository(t *testing.T) (gitopswriter.Config, []generator.Manifest) {
	t.Helper()
	dir := t.TempDir()
	remote := filepath.Join(dir, "fixture.git")
	git(t, dir, "init", "--bare", "--object-format=sha1", "--initial-branch=main", remote)
	expected := []generator.Manifest{
		deployment(t, projectID, 1),
		manifest(t, "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: openpage-"+projectID+"\n"),
	}
	var entries strings.Builder
	for _, m := range expected {
		blob := fixtureObject(t, remote, "blob", m.Content)
		fmt.Fprintf(&entries, "100644 blob %s\t%s\n", blob, filename(t, m))
	}
	project := fixtureInput(t, remote, entries.String(), "mktree")
	projects := fixtureInput(t, remote, fmt.Sprintf("040000 tree %s\t%s\n", project, projectID), "mktree")
	root := fixtureInput(t, remote, fmt.Sprintf("040000 tree %s\tprojects\n", projects), "mktree")
	tip := fixtureCommit(t, remote, root, "")
	git(t, remote, "update-ref", "refs/heads/main", tip)
	return gitopswriter.Config{RepoURL: remote, Branch: "main", LocalPath: filepath.Join(dir, "checkout"),
		AuthorName: "Writer Test", AuthorEmail: "writer@example.test"}, expected
}

func fixtureCommit(t *testing.T, repo, tree, parent string) string {
	header := "tree " + tree + "\n"
	if parent != "" {
		header += "parent " + parent + "\n"
	}
	return fixtureObject(t, repo, "commit", header+
		"author Test <writer@example.test> 1000000000 +0000\n"+
		"committer Test <writer@example.test> 1000000000 +0000\n\nFixture\n")
}

func fixtureObject(t *testing.T, repo, kind, body string) string {
	t.Helper()
	out := fixtureInput(t, repo, body, "hash-object", "-t", kind, "-w", "--stdin")
	return out
}

func fixtureInput(t *testing.T, repo, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Stdin = repo, strings.NewReader(input)
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git fixture %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
