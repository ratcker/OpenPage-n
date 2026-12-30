package manifestgenerator

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/command"
	"github.com/ratcker/OpenPage-n/engine/internal/logging"
	"github.com/ratcker/OpenPage-n/engine/internal/validate"
)

// Render рендерит локальный chart по подготовленным values в формате YAML или JSON.
func Render(ctx context.Context, chartDir, release, namespace string, values []byte) ([]Manifest, error) {
	if chartDir == "" || namespace == "" {
		return nil, errors.New("укажите каталог чарта и пространство имён")
	}
	dir, err := filepath.Abs(chartDir)
	if err != nil {
		return nil, fmt.Errorf("не удалось определить путь к чарту: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("не удалось загрузить чарт: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("путь к чарту %q не указывает на каталог", dir)
	}

	cmd := command.New(ctx, "helm", "template", "--dry-run=client",
		"--namespace", namespace, "--values", "-", "--", release, dir)
	cmd.Stdin = bytes.NewReader(values)
	start := time.Now()
	output, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("ошибка команды helm template: %w", ctx.Err())
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return nil, fmt.Errorf("ошибка команды helm template: %w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return nil, fmt.Errorf("ошибка команды helm template: %w", err)
	}
	manifests, err := splitManifests(output)
	if err != nil {
		return nil, err
	}
	logger := slog.Default()
	if id, ok := strings.CutPrefix(namespace, "openpage-"); ok && validate.UUID(id) {
		logger = logging.Project(ctx, id)
	}
	logger.Info("Helm подготовил манифесты", "event", "manifest.rendered", "manifests", len(manifests), "duration", time.Since(start))
	return manifests, nil
}

func splitManifests(output []byte) ([]Manifest, error) {
	// Helm отделяет манифесты строкой ---. Сохраняем исходный YAML каждого ресурса.
	docs := bytes.Split(bytes.TrimPrefix(output, []byte("---\n")), []byte("\n---\n"))
	manifests := make([]Manifest, 0, len(docs))
	for i, doc := range docs {
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		content := string(doc)
		if i < len(docs)-1 {
			content += "\n"
		}
		manifest, err := ParseManifest(content)
		if err != nil {
			return nil, fmt.Errorf("не удалось прочитать сформированный манифест %d: %w", i+1, err)
		}
		manifests = append(manifests, manifest)
	}
	slices.SortFunc(manifests, func(a, b Manifest) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return manifests, nil
}
