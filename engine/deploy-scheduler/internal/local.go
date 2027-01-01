package deployscheduler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
)

// localCluster применяет одобренные манифесты напрямую в тестовом K3s.
// Для него подходит только локальный kubeconfig.
type localCluster struct {
	client dynamic.Interface
}

const localOwner = "openpage/local-project"
const manifestHash = "openpage/manifest-sha256"

var localResources = map[string]schema.GroupVersionResource{
	"Service":               {Version: "v1", Resource: "services"},
	"PersistentVolumeClaim": persistentVolumeClaims,
	"Deployment":            {Group: "apps", Version: "v1", Resource: "deployments"},
	"StatefulSet":           {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"SealedSecret":          {Group: "bitnami.com", Version: "v1alpha1", Resource: "sealedsecrets"},
	"Ingress":               {Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"},
	"NetworkPolicy":         {Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"},
}

type localRelease struct {
	namespace *unstructured.Unstructured
	objects   []*unstructured.Unstructured
}

func localManifests(id string, manifests []generator.Manifest) (localRelease, error) {
	var release localRelease
	if !validate.UUID(id) {
		return release, errors.New("некорректный UUID проекта")
	}
	namespace := "openpage-" + id
	var isolation *unstructured.Unstructured
	for _, m := range manifests {
		obj := &unstructured.Unstructured{}
		data, err := yaml.ToJSON([]byte(m.Content))
		if err != nil || obj.UnmarshalJSON(data) != nil || obj.GetName() == "" {
			return release, errors.New("некорректный локальный манифест")
		}
		labels := obj.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[localOwner] = id
		obj.SetLabels(labels)
		if obj.GetKind() == "Namespace" {
			if obj.GetAPIVersion() != "v1" || obj.GetName() != namespace || labels["openpage/project-id"] != id || release.namespace != nil {
				return release, errors.New("неверное пространство имён проекта")
			}
			release.namespace = obj
			continue
		}
		switch obj.GetKind() {
		case "NetworkPolicy":
			if strings.HasPrefix(obj.GetName(), "gateway-") {
				if err := localGatewayPolicy(obj); err != nil {
					return release, err
				}
			}
		case "HTTPRoute":
			if err := localIngress(obj); err != nil {
				return release, err
			}
		case "PersistentVolumeClaim":
			if err := unstructured.SetNestedField(obj.Object, "local-path", "spec", "storageClassName"); err != nil {
				return release, errors.New("некорректная заявка на том проекта")
			}
		}
		resource, known := localResources[obj.GetKind()]
		if !known || obj.GetAPIVersion() != resource.GroupVersion().String() || obj.GetNamespace() != namespace {
			return release, errors.New("неожиданный тип или пространство имён локального манифеста")
		}
		// Вычисляем хеш до того, как Kubernetes заполнит поля по умолчанию.
		spec, err := obj.MarshalJSON()
		if err != nil {
			return release, errors.New("не удалось сериализовать локальный ресурс")
		}
		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[manifestHash] = fmt.Sprintf("%x", sha256.Sum256(spec))
		obj.SetAnnotations(annotations)
		if obj.GetKind() == "NetworkPolicy" && obj.GetName() == "project-internal" {
			isolation = obj
			continue
		}
		release.objects = append(release.objects, obj)
	}
	if release.namespace == nil || isolation == nil || len(release.objects) == 0 {
		return release, errors.New("неполный набор ресурсов для выпуска проекта")
	}
	// В K3s применяем изоляцию до создания первых подов.
	release.objects = append([]*unstructured.Unstructured{isolation}, release.objects...)
	return release, nil
}

// В kube-system работают и другие сервисы. Пускаем только Traefik.
func localGatewayPolicy(policy *unstructured.Unstructured) error {
	rules, _, err := unstructured.NestedSlice(policy.Object, "spec", "ingress")
	if err != nil || len(rules) != 1 {
		return errors.New("ожидалось одно входящее правило для шлюза")
	}
	rule, ok := rules[0].(map[string]any)
	if !ok {
		return errors.New("некорректное правило для шлюза")
	}
	rule["from"] = []any{map[string]any{
		"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "kube-system"}},
		"podSelector":       map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/name": "traefik"}},
	}}
	return unstructured.SetNestedSlice(policy.Object, rules, "spec", "ingress")
}

// При замене Gateway на Traefik сохраняем хост, порт и путь без переписывания префикса.
func localIngress(route *unstructured.Unstructured) error {
	hosts, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
	rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	if len(hosts) != 1 || len(rules) == 0 {
		return errors.New("некорректный маршрут проекта")
	}
	var paths []any
	for _, item := range rules {
		rule, _ := item.(map[string]any)
		matches, _, _ := unstructured.NestedSlice(rule, "matches")
		refs, _, _ := unstructured.NestedSlice(rule, "backendRefs")
		if len(matches) != 1 || len(refs) != 1 {
			return errors.New("у каждого маршрута проекта должны быть одно условие и один целевой сервис")
		}
		match, _ := matches[0].(map[string]any)
		ref, _ := refs[0].(map[string]any)
		path, _, _ := unstructured.NestedString(match, "path", "value")
		kind, _, _ := unstructured.NestedString(match, "path", "type")
		if kind != "PathPrefix" || path == "" || ref["name"] == nil || ref["port"] == nil {
			return errors.New("неподдерживаемый локальный маршрут")
		}
		service := map[string]any{"name": ref["name"], "port": map[string]any{"number": ref["port"]}}
		paths = append(paths, map[string]any{
			"pathType": "Prefix", "path": path, "backend": map[string]any{"service": service},
		})
	}
	route.SetAPIVersion("networking.k8s.io/v1")
	route.SetKind("Ingress")
	route.Object["spec"] = map[string]any{
		"ingressClassName": "traefik",
		"rules":            []any{map[string]any{"host": hosts[0], "http": map[string]any{"paths": paths}}},
	}
	return nil
}

func (c localCluster) namespace(ctx context.Context, id string) (*unstructured.Unstructured, error) {
	name := "openpage-" + id
	ns, err := c.client.Resource(namespaces).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("не удалось проверить локальное пространство имён")
	}
	if ns.GetUID() == "" || ns.GetName() != name || ns.GetLabels()["openpage/project-id"] != id || ns.GetLabels()[localOwner] != id {
		return nil, errors.New("локальное пространство имён принадлежит другому владельцу")
	}
	return ns, nil
}

func (c localCluster) Write(ctx context.Context, id string, manifests []generator.Manifest) error {
	ok, err := c.reconcile(ctx, id, manifests, true)
	if err == nil && !ok {
		return errors.New("Kubernetes подтвердил не все ресурсы локального выпуска")
	}
	return err
}

func (c localCluster) MatchesRemote(ctx context.Context, id string, manifests []generator.Manifest) (bool, error) {
	return c.reconcile(ctx, id, manifests, false)
}

// После прерванного обновления проверяем весь набор, включая устаревшие ресурсы.
// Удалять можно только объекты этого проекта.
func (c localCluster) reconcile(ctx context.Context, id string, manifests []generator.Manifest, apply bool) (bool, error) {
	release, err := localManifests(id, manifests)
	if err != nil {
		return false, err
	}
	ns, err := c.namespace(ctx, id)
	if err != nil {
		return false, err
	}
	if ns == nil {
		if !apply {
			return false, nil
		}
		ns, err = c.client.Resource(namespaces).Create(ctx, release.namespace, metav1.CreateOptions{})
		if err != nil {
			return false, fmt.Errorf("не удалось создать локальное пространство имён: %s", apierrors.ReasonForError(err))
		}
	}
	if ns.GetDeletionTimestamp() != nil {
		return false, errors.New("пространство имён проекта удаляется")
	}
	desired := make(map[string]string)
	for _, obj := range release.objects {
		kind, name := obj.GetKind(), obj.GetName()
		desired[kind+"/"+name] = obj.GetAnnotations()[manifestHash]
		if apply {
			resource := c.client.Resource(localResources[kind]).Namespace(ns.GetName())
			_, err := resource.Apply(ctx, name, obj, metav1.ApplyOptions{FieldManager: "openpage-local"})
			if err != nil {
				return false, fmt.Errorf("не удалось применить %s/%s: %s", kind, name, apierrors.ReasonForError(err))
			}
		}
	}
	for kind, gvr := range localResources {
		resource := c.client.Resource(gvr).Namespace(ns.GetName())
		list, err := resource.List(ctx, metav1.ListOptions{LabelSelector: localOwner + "=" + id})
		if err != nil {
			return false, fmt.Errorf("не удалось получить список локальных ресурсов %s: %s", kind, apierrors.ReasonForError(err))
		}
		for i := range list.Items {
			obj := &list.Items[i]
			key := kind + "/" + obj.GetName()
			if hash, ok := desired[key]; ok {
				if obj.GetAnnotations()[manifestHash] != hash || obj.GetDeletionTimestamp() != nil {
					return false, nil
				}
				delete(desired, key)
				continue
			}
			if kind == "PersistentVolumeClaim" {
				continue // Том с данными сохраняем до удаления проекта.
			}
			if !apply {
				return false, nil
			}
			uid := obj.GetUID()
			if obj.GetLabels()[localOwner] != id || uid == "" {
				return false, errors.New("локальный ресурс принадлежит другому владельцу")
			}
			err := resource.Delete(ctx, obj.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
			if err != nil && !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("не удалось удалить устаревший ресурс %s: %s", key, apierrors.ReasonForError(err))
			}
		}
	}
	return len(desired) == 0, nil
}

func (c localCluster) runStep(ctx context.Context, d projectDeletion, step string) (bool, error) {
	id := d.ID
	if !validate.UUID(id) {
		return false, errors.New("некорректный UUID проекта")
	}
	switch step {
	case "gitops", "argocd", "ghcr":
		// Локальный релиз обходится без внешних сервисов. Образы хранятся в томе реестра.
		return true, nil
	case "namespace":
		ns, err := c.namespace(ctx, id)
		if err != nil {
			return false, err
		}
		if ns != nil {
			if ns.GetDeletionTimestamp() == nil {
				uid := ns.GetUID()
				err := c.client.Resource(namespaces).Delete(ctx, ns.GetName(), metav1.DeleteOptions{
					Preconditions: &metav1.Preconditions{UID: &uid},
				})
				if err != nil && !apierrors.IsNotFound(err) {
					return false, errors.New("не удалось удалить локальное пространство имён")
				}
			}
			return false, nil
		}
		live := false
		err = listObjects(ctx, c.client.Resource(persistentVolumes), func(pv *unstructured.Unstructured) {
			live = live || field(pv, "spec", "claimRef", "namespace") == "openpage-"+id
		})
		return !live && err == nil, err
	default:
		return false, errors.New("неизвестный шаг очистки")
	}
}
