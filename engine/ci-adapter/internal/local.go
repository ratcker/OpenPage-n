package ciadapter

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
)

//go:embed scan.sh
var scanScript string

var buildPods = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

const (
	checkoutImage = "docker.io/alpine/git:v2.56.1@sha256:af4922c521d27bb75cb34e3c88c763134fec1d454a8e1f857a17558f5ea52fb1"
	builderImage  = "ghcr.io/osscontainertools/kaniko:v1.26.2@sha256:c188aa3cec374a425a0b44014c8ad1b8b188e61d70f2923e3b1d6ad0c6785868"
	workspace     = "/openpage-source"
	sourceDir     = workspace + "/repo"
)

// Каталог Git оставляем вне контекста сборки. Пути передаём аргументами,
// чтобы оболочка не исполняла их как часть скрипта.
const checkoutSource = `
mkdir repo
cd repo
export GIT_DIR=/tmp/checkout GIT_WORK_TREE="$PWD" GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=https
format=sha1
if [ "${#2}" = 64 ]; then format=sha256; fi
git init -q --object-format="$format"
git -c http.followRedirects=false fetch --depth=1 --no-tags "$1" "$2"
git checkout "$2" -- .
for entry in "$3" "$4"; do
  case "$(realpath "./$entry")" in
    "$PWD"|"$PWD"/*) ;;
    *) echo "Build path escapes checkout" >&2; exit 1 ;;
  esac
done
`

const checkoutScript = checkoutSource + `test -f "$3" || { echo "OpenPage: invalid Dockerfile" >&2; exit 1; }
test -d "$4" || { echo "OpenPage: invalid build context" >&2; exit 1; }
`

func checkLocalRegistry(registry string) error {
	host, port, err := net.SplitHostPort(registry)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || len(validation.IsDNS1123Subdomain(host)) > 0 || portErr != nil || n == 0 {
		return errors.New("в CI_LOCAL_REGISTRY укажите DNS-имя и порт, например registry:5000")
	}
	return nil
}

// Имя реестра доступно только внутри сети Docker. Узнаём адрес при создании Pod,
// чтобы смена IP реестра не помешала очистке.
func addRegistryAlias(ctx context.Context, pod *unstructured.Unstructured, registry string) error {
	host, _, err := net.SplitHostPort(registry)
	if err != nil {
		return err
	}
	if net.ParseIP(host) != nil {
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(addrs) == 0 {
		return errors.New("не удалось определить адрес локального реестра образов")
	}
	return unstructured.SetNestedSlice(pod.Object, []any{map[string]any{
		"ip": addrs[0].String(), "hostnames": []any{host},
	}}, "spec", "hostAliases")
}

func localBuildPod(b *build, service string) *unstructured.Unstructured {
	config := b.Config.Services[service]
	// Kubernetes раскрывает $(VAR) и $$ даже в аргументах контейнера.
	escape := func(value string) string { return strings.ReplaceAll(value, "$", "$$") }
	mount := map[string]any{"name": "source", "mountPath": workspace}
	checkout := map[string]any{
		"name": "checkout", "image": checkoutImage,
		"workingDir":   workspace,
		"command":      []any{"/bin/sh", "-ec"},
		"args":         []any{checkoutScript, "checkout", escape(b.RepoURL), b.SHA, escape(config.Dockerfile), escape(config.Context)},
		"volumeMounts": []any{mount},
		"securityContext": map[string]any{
			"runAsUser": int64(1000), "allowPrivilegeEscalation": false,
			"capabilities": map[string]any{"drop": []any{"ALL"}},
		},
	}
	builder := map[string]any{
		"name": "build", "image": builderImage,
		"args": []any{
			"--context=dir://" + sourceDir + "/" + escape(config.Context),
			"--dockerfile=" + sourceDir + "/" + escape(config.Dockerfile),
			"--destination=" + b.repository(service) + ":" + b.ID,
			"--insecure-registry=" + b.localRegistry,
			"--digest-file=/output/digest",
		},
		"volumeMounts":    []any{mount, map[string]any{"name": "output", "mountPath": "/output"}},
		"securityContext": map[string]any{"allowPrivilegeEscalation": false},
	}
	scanner := map[string]any{
		"name": "scan", "image": "docker.io/aquasec/trivy@sha256:bcc376de8d77cfe086a917230e818dc9f8528e3c852f7b1aff648949b6258d1c",
		"command": []any{"/bin/sh", "-c"}, "args": []any{escape(scanScript)},
		"env": []any{map[string]any{"name": "LOCAL_REPOSITORY", "value": b.repository(service)}},
		"volumeMounts": []any{
			map[string]any{"name": "output", "mountPath": "/output", "readOnly": true},
			map[string]any{"name": "database", "mountPath": "/trivy-db"},
		},
		"securityContext": checkout["securityContext"],
	}
	pod := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"spec": map[string]any{
			"automountServiceAccountToken": false, "enableServiceLinks": false,
			"restartPolicy": "Never", "activeDeadlineSeconds": int64(6300),
			"securityContext": map[string]any{
				"fsGroup": int64(1000), "seccompProfile": map[string]any{"type": "RuntimeDefault"},
			},
			"initContainers": []any{checkout, builder}, "containers": []any{scanner},
			"volumes": []any{
				map[string]any{"name": "source", "emptyDir": map[string]any{}},
				map[string]any{"name": "output", "emptyDir": map[string]any{}},
				map[string]any{"name": "database", "persistentVolumeClaim": map[string]any{"claimName": "trivy-db"}},
			},
		},
	}}
	setRunMetadata(pod, b, service)
	return pod
}

// Точный отпечаток аргумента до перевода комментариев в scan.sh. Так уже запущенные
// Pod пройдут проверку после обновления адаптера без ослабления проверки команд.
func previousScan(args any) bool {
	values, ok := args.([]any)
	if !ok || len(values) != 1 {
		return false
	}
	script, ok := values[0].(string)
	return ok && fmt.Sprintf("%x", sha256.Sum256([]byte(script))) == "96504c175eef34e0ec8295c32388635212a87527ab121e20ddba54e070d41167"
}

// При проверке Pod сравниваем команды и параметры сборки. Поля, которые
// планировщик и kubelet добавляют по умолчанию, могут отличаться.
func verifyPodSpec(pod, expected *unstructured.Unstructured) error {
	// Старый Pod можно удалить после обновления. Подтвердить digest в localPodResult
	// может только сканер, поэтому результат старого сборщика не засчитывается.
	if legacyBuilder(pod) {
		expected = expected.DeepCopy()
		spec := expected.Object["spec"].(map[string]any)
		init := spec["initContainers"].([]any)
		init[0].(map[string]any)["args"].([]any)[0] = checkoutSource + "test -f \"$3\" && test -d \"$4\"\n"
		builder := init[1].(map[string]any)
		args := builder["args"].([]any)
		args[len(args)-1] = "--digest-file=/dev/termination-log"
		builder["volumeMounts"] = builder["volumeMounts"].([]any)[:1]
		spec["containers"] = []any{builder}
		spec["initContainers"] = init[:1]
	}

	for _, key := range []string{"initContainers", "containers"} {
		actual, _, _ := unstructured.NestedSlice(pod.Object, "spec", key)
		want, _, _ := unstructured.NestedSlice(expected.Object, "spec", key)
		if len(actual) != len(want) || len(want) == 0 {
			return errors.New("количество контейнеров сборки отличается от ожидаемого")
		}
		for i := range actual {
			container, _ := actual[i].(map[string]any)
			required := want[i].(map[string]any)
			for _, field := range []string{"name", "image", "command", "args", "workingDir", "env", "volumeMounts"} {
				if !reflect.DeepEqual(container[field], required[field]) {
					if field == "args" && required["name"] == "scan" && previousScan(container[field]) {
						continue
					}
					return fmt.Errorf("в Pod сборки значение поля %s.%s отличается от ожидаемого", key, field)
				}
			}
		}
	}
	return nil
}

func legacyBuilder(pod *unstructured.Unstructured) bool {
	containers, _, _ := unstructured.NestedSlice(pod.Object, "spec", "containers")
	if len(containers) != 1 {
		return false
	}
	c, _ := containers[0].(map[string]any)
	return c["name"] == "build"
}

func localPodResult(pod *unstructured.Unstructured, repository string) (buildPatch, bool) {
	service := pod.GetLabels()["openpage.rf/service"]
	failed := buildPatch{FailedService: service}
	phase, _, _ := unstructured.NestedString(pod.Object, "status", "phase")
	switch phase {
	case "Failed":
		return failed, true
	case "Succeeded":
		statuses, _, _ := unstructured.NestedSlice(pod.Object, "status", "containerStatuses")
		if len(statuses) != 1 || legacyBuilder(pod) {
			return failed, true
		}
		item, _ := statuses[0].(map[string]any)
		message, _, _ := unstructured.NestedString(item, "state", "terminated", "message")
		digest := strings.TrimSpace(message)
		if item["name"] != "scan" || !digestPattern.MatchString(digest) {
			return failed, true
		}
		return buildPatch{ImageDigests: map[string]string{service: repository + "@" + digest}}, true
	default:
		return buildPatch{}, false
	}
}
