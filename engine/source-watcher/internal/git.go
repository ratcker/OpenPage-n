package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

const branch = "refs/heads/openpage"
const defaultGitTimeout = 30 * time.Second

// RemoteSHA читает SHA ветки опенпейч без клонирования репозитория.
func RemoteSHA(ctx context.Context, repository string) (string, error) {
	if !validate.RepositoryURL(repository) {
		return "", errors.New("repository must be a public HTTPS URL")
	}

	// Для прямых вызовов тоже нужен тайм-аут; CLI задаёт свой срок через контекст.
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultGitTimeout)
		defer cancel()
	}

	workDir, err := os.MkdirTemp("", "source-watcher-")
	if err != nil {
		return "", fmt.Errorf("create Git working directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	cmd := exec.CommandContext(ctx, "git",
		"-c", "credential.helper=", "-c", "http.followRedirects=false",
		"ls-remote", "--exit-code", "--refs", repository, branch)
	cmd.Dir = workDir
	cmd.Env = gitEnvironment()
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("git ls-remote timed out: %w", ctx.Err())
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 2 {
			return "", fmt.Errorf("branch %s not found", branch)
		}
		return "", fmt.Errorf("git ls-remote failed: %w", err)
	}
	sha, ref, found := strings.Cut(strings.TrimSuffix(string(output), "\n"), "\t")
	if !found || ref != branch || !validate.SHA(sha) {
		return "", errors.New("invalid git ls-remote response")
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
