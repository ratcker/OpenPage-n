package services_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ratcker/OpenPage-n/engine/internal/services"
)

func TestRoutePrefixes(t *testing.T) {
	for _, path := range []string{"", "api", "//", "/v1//auth", "/.", "/../auth", "/v1/%2e.", "/api#foo", "/api?foo",
		"/api%2Fauth", "/%5c", "/%00", "/api%", "/hello world", "/" + strings.Repeat("a", 1024)} {
		if err := (services.RouteSet{}).Add(path); err == nil {
			t.Errorf("принят недопустимый маршрут %q", path)
		}
	}
	paths := services.RouteSet{}
	for _, path := range []string{"/", "/api", "/api/v1/", "/%D0%B0", "/" + strings.Repeat("a", 1023)} {
		if err := paths.Add(path); err != nil {
			t.Errorf("маршрут %q отклонён: %v", path, err)
		}
	}
	for _, path := range []string{"/", "/api/", "/%61pi", "/api/v1"} {
		if err := paths.Add(path); err == nil {
			t.Errorf("не обнаружен повтор %q", path)
		}
	}
	for i := len(paths); i < 16; i++ {
		if err := paths.Add(fmt.Sprintf("/%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if paths.Add("/extra") == nil {
		t.Fatal("превышено число правил HTTPRoute")
	}
}
