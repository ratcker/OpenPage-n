package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/command"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

const branch = "refs/heads/openpage"
const defaultGitTimeout = 30 * time.Second

// RemoteSHA читает SHA ветки опенпейч без клонирования репозитория.
func RemoteSHA(ctx context.Context, repository string) (string, error) {
	if !validate.RepositoryURL(repository) {
		return "", errors.New("укажите публичный HTTPS-адрес репозитория")
	}

	// Для прямых вызовов тоже нужен тайм-аут; CLI задаёт свой срок через контекст.
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultGitTimeout)
		defer cancel()
	}

	workDir, err := os.MkdirTemp("", "source-watcher-")
	if err != nil {
		return "", fmt.Errorf("не удалось создать рабочий каталог Git: %w", err)
	}
	defer os.RemoveAll(workDir)

	cmd := command.New(ctx, "git",
		"-c", "credential.helper=", "-c", "http.followRedirects=false",
		"ls-remote", "--exit-code", "--refs", repository, branch)
	cmd.Dir = workDir
	cmd.Env = gitEnvironment()
	output, err := cmd.Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("истекло время ожидания git ls-remote: %w", ctx.Err())
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 2 {
			return "", fmt.Errorf("ветка %s не найдена", branch)
		}
		return "", fmt.Errorf("ошибка команды git ls-remote: %w", err)
	}
	sha, ref, found := strings.Cut(strings.TrimSuffix(string(output), "\n"), "\t")
	if !found || ref != branch || !validate.SHA(sha) {
		return "", errors.New("некорректный ответ git ls-remote")
	}
	return sha, nil
}

func gitEnvironment() []string {
	// Передаём Git только окружение, необходимое для HTTPS, без пользовательских настроек Git.
	var env []string
	for _, name := range []string{"PATH", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
	)
}
