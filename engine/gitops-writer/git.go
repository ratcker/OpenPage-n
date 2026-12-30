package gitopswriter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/command"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

var (
	errDirtyCheckout  = errors.New("в рабочей копии GitOps есть незафиксированные изменения")
	errNonFastForward = errors.New("рабочую копию GitOps нельзя обновить в режиме fast-forward")
)

func (w *Writer) syncRepository(ctx context.Context) (string, error) {
	repo := w.config.LocalPath
	exists, err := isDirectory(repo)
	if err != nil {
		return "", err
	}
	if exists {
		entries, err := os.ReadDir(repo)
		if err != nil {
			return "", err
		}
		exists = len(entries) != 0
	}
	if !exists {
		if err := w.clone(ctx); err != nil {
			return "", err
		}
	}
	if ok, err := isDirectory(filepath.Join(repo, ".git")); err != nil || !ok {
		return "", errors.New("локальный путь должен указывать на отдельный клон репозитория Git")
	}
	top, err := w.git(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return "", err
	}
	if top != resolved {
		return "", errors.New("локальный путь не совпадает с корнем рабочей копии Git")
	}
	fetchURL, err := w.git(ctx, repo, "remote", "get-url", "--all", "origin")
	if err != nil {
		return "", err
	}
	pushURL, err := w.git(ctx, repo, "remote", "get-url", "--push", "--all", "origin")
	if err != nil {
		return "", err
	}
	if fetchURL != w.config.RepoURL || pushURL != w.config.RepoURL {
		return "", errors.New("адрес origin не совпадает с адресом репозитория в настройках")
	}

	branchRef := "refs/heads/" + w.config.Branch
	head, err := w.git(ctx, repo, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return "", err
	}
	if head != branchRef {
		return "", errors.New("в рабочей копии выбрана другая ветка")
	}
	// После аварийной остановки Git мог оставить index.lock. Он также может
	// принадлежать живому процессу, поэтому не удаляем его и работаем в отдельном клоне.
	if _, err := os.Lstat(filepath.Join(repo, ".git", "index.lock")); err == nil {
		return "", errDirtyCheckout
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	status, err := w.git(ctx, repo, "status", "--porcelain=v1", "--untracked-files=all", "--ignored")
	if err != nil {
		return "", err
	}
	if status != "" {
		return "", errDirtyCheckout
	}
	if _, err := w.git(ctx, repo, "fetch", "--no-tags", "--no-recurse-submodules", "origin", branchRef); err != nil {
		return "", err
	}
	if _, err := w.git(ctx, repo, "merge-base", "--is-ancestor", "HEAD", "FETCH_HEAD"); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", errNonFastForward
		}
		return "", fmt.Errorf("не удалось обновить локальную ветку в режиме fast-forward: %w", err)
	}
	if _, err := w.git(ctx, repo, "merge", "--ff-only", "FETCH_HEAD"); err != nil {
		return "", err
	}
	return w.git(ctx, repo, "rev-parse", "HEAD")
}

func (w *Writer) clone(ctx context.Context) error {
	parent := filepath.Dir(w.config.LocalPath)
	dir, err := os.MkdirTemp(parent, ".gitops-clone-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if _, err := w.git(ctx, parent, "clone", "--no-local", "--no-tags", "--single-branch",
		"--branch", w.config.Branch, "--", w.config.RepoURL, dir); err != nil {
		return err
	}
	return os.Rename(dir, w.config.LocalPath)
}

func (w *Writer) publish(ctx context.Context, projectID, message string) error {
	repo := w.config.LocalPath
	path := "projects/" + projectID
	if _, err := w.git(ctx, repo, "add", "-A", "--", path); err != nil {
		return err
	}
	if _, err := w.git(ctx, repo, "diff", "--cached", "--quiet", "--", path); err == nil {
		logging.Project(ctx, projectID).Info("Манифесты в GitOps уже актуальны", "event", "gitops.unchanged")
		return nil
	} else {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return err
		}
	}
	if _, err := w.git(ctx, repo, "commit", "--no-gpg-sign", "-m", message, "--", path); err != nil {
		return err
	}
	_, err := w.git(ctx, repo, "push", "--no-follow-tags", "--recurse-submodules=no",
		"origin", "HEAD:refs/heads/"+w.config.Branch)
	if err == nil {
		logging.Project(ctx, projectID).Info("Изменения отправлены в GitOps", "event", "gitops.pushed")
	}
	return err
}

func (w *Writer) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := w.gitOutput(ctx, dir, args...)
	return strings.TrimSuffix(string(out), "\n"), err
}

func (w *Writer) gitOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := command.New(ctx, "git", args...)
	cmd.Dir = dir
	// stderr может содержать чувствительные данные из SSH или удалённых хуков.
	cmd.Stderr = io.Discard
	// Переменные Git из окружения могут перенаправить команду в другой репозиторий.
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "GIT_") {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	cmd.Env = append(cmd.Env,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=file:ssh",
		"GIT_AUTHOR_NAME="+w.config.AuthorName,
		"GIT_AUTHOR_EMAIL="+w.config.AuthorEmail,
		"GIT_COMMITTER_NAME="+w.config.AuthorName,
		"GIT_COMMITTER_EMAIL="+w.config.AuthorEmail,
	)
	if key := w.config.SSHKeyPath; key != "" {
		quoted := "'" + strings.ReplaceAll(key, "'", "'\\''") + "'"
		cmd.Env = append(cmd.Env,
			"GIT_SSH_COMMAND=ssh -F "+os.DevNull+" -o BatchMode=yes -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -i "+quoted)
	}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("ошибка команды git %s: %w", args[0], err)
	}
	return out, nil
}

func lockRepository(ctx context.Context, path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("файл блокировки репозитория должен быть обычным файлом")
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return file, nil
		} else if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
