package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
	"github.com/ratcker/OpenPage-n/engine/manifest-generator"
)

func main() {
	logging.Setup("manifest-generator", os.Stderr)
	dir := flag.String("dir", "", "каталог проекта с файлом release.yaml")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Запуск из engine/: go run ./manifest-generator/cmd -dir <каталог проекта>")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *dir == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := generate(ctx, *dir); err != nil {
		slog.Error("Не удалось сгенерировать манифесты", "event", "manifest.failed", "error", err)
		os.Exit(1)
	}
}

func generate(ctx context.Context, dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	projectID, manifests, err := manifestgenerator.RenderReleaseFile(ctx, "charts/openpage-app", filepath.Join(dir, "release.yaml"))
	if err != nil {
		return err
	}
	if err := saveManifests(dir, manifests); err != nil {
		return fmt.Errorf("не удалось сохранить манифесты: %w", err)
	}

	slog.Info("Манифесты сохранены", "event", "manifest.saved", "project_id", projectID, "manifests", len(manifests))
	fmt.Printf("Создано манифестов: %d\n", len(manifests))
	for _, manifest := range manifests {
		fmt.Printf("  %s/%s\n", manifest.Kind, manifest.Name)
	}
	fmt.Printf("\nКаталог манифестов: %s\n", filepath.Join(dir, "manifests"))
	return nil
}
