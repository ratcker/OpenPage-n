// Пакет services задаёт общие правила для сервисов проекта на всех этапах выпуска.
package services

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const MaxCount = 2

var (
	serviceName = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	routePath   = regexp.MustCompile(`^/([a-zA-Z0-9._~!$&'()*+,;=:@/-]|%[0-9a-fA-F]{2})*$`)
)

// Идентификатор не меняется при повторной регистрации и смене ревизии.
func ID(projectID, name string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(projectID) + "/" + name))
	return fmt.Sprintf("%x", sum[:16])
}

// Порядок ключей JSONB и обхода map не должен влиять на сборку и манифесты.
func Names[T any](items map[string]T) []string {
	names := make([]string, 0, len(items))
	for name := range items {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Имя становится DNS-меткой Service в пространстве имён проекта.
func ValidName(name string) bool {
	return serviceName.MatchString(name) && name != "postgresql" && name != "kubernetes" && name != "localhost"
}

func CheckEnvironment[T any](env, secrets map[string]T, postgres bool) error {
	if _, exists := env["DB_PASSWORD"]; exists {
		return errors.New("DB_PASSWORD нужно передавать как секрет")
	}
	for name := range secrets {
		if _, exists := env[name]; exists {
			return errors.New("имена переменных в config.env и config.secrets не должны совпадать")
		}
	}
	if postgres {
		for _, name := range []string{"DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DATABASE_URL"} {
			_, inEnv := env[name]
			_, inSecrets := secrets[name]
			if inEnv || inSecrets {
				return fmt.Errorf("переменная %s зарезервирована для PostgreSQL", name)
			}
		}
	}
	return nil
}

func CheckPort(port *int, routes []string) error {
	if port == nil && len(routes) != 0 {
		return errors.New("для публичных маршрутов укажите порт")
	}
	if port != nil && (*port < 1 || *port > 65535) {
		return errors.New("порт сервиса должен быть в диапазоне от 1 до 65535")
	}
	return nil
}

// Все сервисы проекта делят один HTTPRoute. PathPrefix не различает /api и /api/.
type RouteSet map[string]bool

func (paths RouteSet) Add(path string) error {
	if len(paths) >= 16 {
		return errors.New("в проекте допустимо не более 16 публичных маршрутов")
	}
	if len(path) > 1024 || !routePath.MatchString(path) || strings.Contains(path, "//") {
		return errors.New("укажите корректный префикс пути от / длиной до 1024 символов")
	}
	decoded, err := url.PathUnescape(path)
	if err != nil || strings.Count(decoded, "/") != strings.Count(path, "/") ||
		strings.ContainsFunc(decoded, func(r rune) bool { return r == '\\' || r < 32 || r == 127 }) {
		return errors.New("недопустимое кодирование пути маршрута")
	}
	for _, segment := range strings.Split(decoded, "/") {
		if segment == "." || segment == ".." {
			return errors.New("в маршруте недопустимы сегменты . и ..")
		}
	}
	key := strings.TrimSuffix(decoded, "/")
	if paths[key] {
		return errors.New("повторяется префикс пути маршрута")
	}
	paths[key] = true
	return nil
}
