package manifestgenerator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"gopkg.in/yaml.v3"
)

// RenderReleaseFile читает release.yaml и возвращает UUID проекта и его манифесты.
func RenderReleaseFile(ctx context.Context, chartDir, path string) (string, []Manifest, error) {
	spec, err := readRelease(path)
	if err != nil {
		return "", nil, err
	}
	values, err := BuildValues(spec)
	if err != nil {
		return "", nil, fmt.Errorf("не удалось подготовить значения для Helm: %w", err)
	}
	projectID := strings.ToLower(spec.Project.ID)
	name := "openpage-" + projectID
	manifests, err := Render(ctx, chartDir, name, name, values)
	if err != nil {
		// В stderr Helm могут быть значения из release.yaml.
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if strings.Contains(string(exit.Stderr), "values don't meet") {
				return "", nil, errors.New("значения не соответствуют схеме чарта Helm")
			}
			return "", nil, fmt.Errorf("ошибка команды helm template: %w", exit)
		}
		return "", nil, err
	}
	return projectID, manifests, nil
}

func readRelease(path string) (ReleaseSpec, error) {
	var spec ReleaseSpec
	file, err := os.Open(path)
	if err != nil {
		return spec, errors.New("не удалось открыть release.yaml")
	}
	defer file.Close()

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&spec); err != nil {
		// При несовпадении типов декодер включает в ошибку само значение.
		if strings.Contains(err.Error(), "cannot unmarshal") {
			return spec, errors.New("в release.yaml указано значение неверного типа")
		}
		// Имена неизвестных полей и фрагменты YAML также приходят от пользователя.
		return spec, errors.New("в release.yaml обнаружено некорректное или неизвестное поле")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return spec, errors.New("файл release.yaml должен содержать ровно один документ YAML")
	}
	return spec, nil
}
