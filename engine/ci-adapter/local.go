package main

import (
	"context"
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

var buildPods = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

const (
	checkoutImage = "docker.io/alpine/git:v2.56.1@sha256:af4922c521d27bb75cb34e3c88c763134fec1d454a8e1f857a17558f5ea52fb1"
	builderImage  = "ghcr.io/osscontainertools/kaniko:v1.26.2@sha256:c188aa3cec374a425a0b44014c8ad1b8b188e61d70f2923e3b1d6ad0c6785868"
	workspace     = "/openpage-source"
	sourceDir     = workspace + "/repo"
)

// Keep the Git database outside the shared build context. Pass user-supplied
// paths as positional arguments, never interpolate them into the script.
const checkoutScript = `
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
test -f "$3" && test -d "$4"
`

func checkLocalRegistry(registry string) error {
	host, port, err := net.SplitHostPort(registry)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || len(validation.IsDNS1123Subdomain(host)) > 0 || portErr != nil || n == 0 {
		return errors.New("CI_LOCAL_REGISTRY must be a DNS hostname and port, e.g. registry:5000")
	}
	return nil
}

// The Compose registry is reachable from the k3s node, but its service name
// belongs to Docker DNS. Resolve it only on creation so cleanup also works
// after the registry container is recreated at a different address.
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
		return fmt.Errorf("cannot resolve local registry %s", host)
	}
	return unstructured.SetNestedSlice(pod.Object, []any{map[string]any{
		"ip": addrs[0].String(), "hostnames": []any{host},
	}}, "spec", "hostAliases")
}

func localBuildPod(b *build, service string) *unstructured.Unstructured {
	config := b.Config.Services[service]
	// Kubernetes expands $(VAR) and $$ in container arguments.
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
			"--digest-file=/dev/termination-log",
		},
		"volumeMounts":    []any{mount},
		"securityContext": map[string]any{"allowPrivilegeEscalation": false},
	}
	pod := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"spec": map[string]any{
			"automountServiceAccountToken": false, "enableServiceLinks": false,
			"restartPolicy": "Never", "activeDeadlineSeconds": int64(3600),
			"securityContext": map[string]any{
				"fsGroup": int64(1000), "seccompProfile": map[string]any{"type": "RuntimeDefault"},
			},
			"initContainers": []any{checkout}, "containers": []any{builder},
			"volumes": []any{map[string]any{"name": "source", "emptyDir": map[string]any{}}},
		},
	}}
	setRunMetadata(pod, b, service)
	return pod
}

// Ignore defaults added by the scheduler and kubelet, but require the same
// checkout, builder and outputs before reading or deleting an existing Pod.
func verifyPodSpec(pod, expected *unstructured.Unstructured) error {
	for _, key := range []string{"initContainers", "containers"} {
		actual, _, _ := unstructured.NestedSlice(pod.Object, "spec", key)
		want, _, _ := unstructured.NestedSlice(expected.Object, "spec", key)
		if len(actual) != 1 || len(want) != 1 {
			return errors.New("unexpected number of build containers")
		}
		container, _ := actual[0].(map[string]any)
		required := want[0].(map[string]any)
		for _, field := range []string{"name", "image", "command", "args", "workingDir"} {
			if !reflect.DeepEqual(container[field], required[field]) {
				return fmt.Errorf("unexpected build Pod %s %s", key, field)
			}
		}
	}
	return nil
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
		if len(statuses) != 1 {
			return failed, true
		}
		item, _ := statuses[0].(map[string]any)
		message, _, _ := unstructured.NestedString(item, "state", "terminated", "message")
		digest := strings.TrimSpace(message)
		if item["name"] != "build" || !digestPattern.MatchString(digest) {
			return failed, true
		}
		return buildPatch{ImageDigests: map[string]string{service: repository + "@" + digest}}, true
	default:
		return buildPatch{}, false
	}
}
