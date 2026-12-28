package gitopswriter

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

// DeleteProject удаляет каталог проекта и проверяет его отсутствие в удалённой ветке.
func (w *Writer) DeleteProject(ctx context.Context, projectID string) error {
	projectID = strings.ToLower(projectID)
	if !validate.UUID(projectID) {
		return errors.New("invalid project UUID")
	}
	ref := "refs/heads/" + w.config.Branch
	if _, err := w.git(ctx, "", "check-ref-format", ref); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "openpage-gitops-delete-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	isolated := *w
	isolated.config.LocalPath = filepath.Join(dir, "checkout")
	if err := isolated.clone(ctx); err != nil {
		return err
	}
	repo := isolated.config.LocalPath
	path := "projects/" + projectID
	if _, err := isDirectory(filepath.Join(repo, "projects")); err != nil {
		return err
	}
	entry, err := isolated.gitOutput(ctx, repo, "ls-tree", "-z", "HEAD", "--", path)
	if err != nil {
		return err
	}
	if len(entry) == 0 {
		slog.Info("Проект уже отсутствует в GitOps", "project_id", projectID)
		return nil
	}
	if !bytes.HasPrefix(entry, []byte("040000 tree ")) {
		return errors.New("the project path in GitOps is not a directory")
	}
	if err := os.RemoveAll(filepath.Join(repo, path)); err != nil {
		return err
	}

	// После сбоя push изменение могло уже попасть в ветку.
	pushErr := isolated.publish(ctx, projectID, "Delete project "+projectID)
	if _, err := isolated.git(ctx, repo, "fetch", "--no-tags", "--no-recurse-submodules", "origin", ref); err != nil {
		return errors.Join(pushErr, err)
	}
	entry, err = isolated.gitOutput(ctx, repo, "ls-tree", "-z", "FETCH_HEAD", "--", path)
	if err != nil || len(entry) != 0 {
		return errors.Join(pushErr, err, errors.New("remote project removal was not confirmed"))
	}
	slog.Info("Удаление проекта из GitOps подтверждено", "project_id", projectID)
	return nil
}
