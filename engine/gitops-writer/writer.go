package gitopswriter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

type Config struct {
	RepoURL     string
	Branch      string
	LocalPath   string
	SSHKeyPath  string
	AuthorName  string
	AuthorEmail string
}

type Writer struct {
	config Config
}

// New настраивает Writer для отдельной рабочей копии GitOps-репозитория.
func New(config Config) (*Writer, error) {
	if config.RepoURL == "" {
		config.RepoURL = "git@github.com:openpage-dot-rf/OpenPage-GitOps.git"
	}
	if config.Branch == "" {
		config.Branch = "main"
	}
	if strings.HasPrefix(config.Branch, "-") {
		return nil, errors.New("некорректное имя ветки Git")
	}
	if config.LocalPath == "" || strings.TrimSpace(config.AuthorName) == "" || strings.TrimSpace(config.AuthorEmail) == "" {
		return nil, errors.New("укажите локальный путь, имя и адрес электронной почты автора")
	}
	local, err := filepath.Abs(config.LocalPath)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(local) == local {
		return nil, errors.New("локальный путь не должен указывать на корень файловой системы")
	}
	config.LocalPath = local

	if !filepath.IsAbs(config.RepoURL) {
		host, path, scp := strings.Cut(config.RepoURL, ":")
		if !strings.HasPrefix(config.RepoURL, "ssh://") &&
			(!scp || host == "" || path == "" || strings.HasPrefix(path, ":") ||
				strings.ContainsAny(host, "/\\") || strings.Contains(config.RepoURL, "://")) {
			return nil, errors.New("укажите SSH-адрес репозитория или абсолютный локальный путь")
		}
		if config.SSHKeyPath == "" {
			return nil, errors.New("для репозитория с доступом по SSH укажите путь к ключу")
		}
		config.SSHKeyPath, err = filepath.Abs(config.SSHKeyPath)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(config.SSHKeyPath)
		if err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("SSH-ключ должен быть доступным для чтения обычным файлом")
		}
	} else {
		config.RepoURL = filepath.Clean(config.RepoURL)
		config.SSHKeyPath = ""
	}
	return &Writer{config: config}, nil
}

// Write заменяет манифесты проекта и публикует изменения в настроенную ветку.
func (w *Writer) Write(ctx context.Context, projectID string, manifests []generator.Manifest) error {
	projectID = strings.ToLower(projectID)
	files, err := projectFiles(projectID, manifests)
	if err != nil {
		return err
	}
	if _, err := w.git(ctx, "", "check-ref-format", "refs/heads/"+w.config.Branch); err != nil {
		return fmt.Errorf("не удалось проверить указанную ветку Git: %w", err)
	}
	repo := w.config.LocalPath
	if err := os.MkdirAll(filepath.Dir(repo), 0755); err != nil {
		return err
	}
	lock, err := lockRepository(ctx, repo+".lock")
	if err != nil {
		return fmt.Errorf("не удалось заблокировать локальный репозиторий: %w", err)
	}
	defer lock.Close()

	base, err := w.syncRepository(ctx)
	if errors.Is(err, errDirtyCheckout) || errors.Is(err, errNonFastForward) {
		// Незавершённую публикацию трудно отличить от ручных правок. Сохраняем рабочую копию.
		logging.Project(ctx, projectID).Warn("Для публикации нужна отдельная копия GitOps", "event", "gitops.isolated", "reason", err)
		dir, err := os.MkdirTemp(filepath.Dir(repo), ".gitops-recovery-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		isolated := *w
		isolated.config.LocalPath = filepath.Join(dir, "checkout")
		base, err := isolated.syncRepository(ctx)
		if err != nil {
			return err
		}
		return isolated.writeProject(ctx, base, projectID, files)
	}
	if err != nil {
		return err
	}
	return w.writeProject(ctx, base, projectID, files)
}

func projectFiles(projectID string, manifests []generator.Manifest) (map[string]string, error) {
	if !validate.UUID(projectID) {
		return nil, errors.New("некорректный UUID проекта")
	}
	if len(manifests) == 0 {
		return nil, errors.New("нужен хотя бы один манифест")
	}
	files := make(map[string]string, len(manifests))
	namespace := "openpage-" + projectID
	for i, manifest := range manifests {
		parsed, err := generator.ParseManifest(manifest.Content)
		if err != nil || parsed != manifest {
			return nil, fmt.Errorf("в манифесте %d некорректный YAML или несогласованные метаданные", i+1)
		}
		if manifest.Kind == "Namespace" {
			if manifest.APIVersion != "v1" || manifest.Namespace != "" || manifest.Name != namespace {
				return nil, fmt.Errorf("манифест %d должен определять пространство имён проекта", i+1)
			}
		} else if manifest.Namespace != namespace {
			return nil, fmt.Errorf("манифест %d должен принадлежать пространству имён проекта", i+1)
		}
		name, err := generator.ManifestFilename(manifest)
		if err != nil {
			return nil, fmt.Errorf("в манифесте %d некорректные метаданные для имени файла", i+1)
		}
		if _, exists := files[name]; exists {
			return nil, fmt.Errorf("имя файла манифеста %d уже занято", i+1)
		}
		files[name] = manifest.Content
	}

	return files, nil
}

func (w *Writer) writeProject(ctx context.Context, base, projectID string, files map[string]string) error {
	repo := w.config.LocalPath
	projects := filepath.Join(repo, "projects")
	exists, err := isDirectory(projects)
	if err != nil {
		return err
	}
	if !exists {
		if err := os.Mkdir(projects, 0755); err != nil {
			return err
		}
		defer os.Remove(projects)
	}
	project := filepath.Join(projects, projectID)
	hadProject, err := isDirectory(project)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(projects, ".gitops-")
	if err != nil {
		return err
	}
	defer os.Remove(work)
	next := filepath.Join(work, "next")
	if err := os.Mkdir(next, 0755); err != nil {
		return err
	}
	defer os.RemoveAll(next)
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(next, name), []byte(content), 0644); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	previous := filepath.Join(work, "previous")
	if hadProject {
		if err := os.Rename(project, previous); err != nil {
			return err
		}
	}
	if err := os.Rename(next, project); err != nil {
		if hadProject {
			return errors.Join(err, os.Rename(previous, project))
		}
		return err
	}

	if err := w.publish(ctx, projectID, "Update project "+projectID); err != nil {
		// Отмена публикации не должна прерывать восстановление рабочей копии.
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_, resetErr := w.git(recovery, repo, "reset", "--mixed", "--no-refresh", base)
		restoreErr := os.RemoveAll(project)
		if restoreErr == nil && hadProject {
			restoreErr = os.Rename(previous, project)
		}
		if recoveryErr := errors.Join(resetErr, restoreErr); recoveryErr != nil {
			logging.Project(ctx, projectID).Error("Не удалось восстановить рабочую копию GitOps", "event", "gitops.restore_failed")
			return errors.Join(err, fmt.Errorf("не удалось восстановить локальный репозиторий: %w", recoveryErr))
		}
		logging.Project(ctx, projectID).Warn("Рабочая копия GitOps восстановлена после ошибки публикации", "event", "gitops.restored")
		return err
	}
	return os.RemoveAll(previous)
}

func isDirectory(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("путь %s должен указывать на каталог без символических ссылок", path)
	}
	return true, nil
}
