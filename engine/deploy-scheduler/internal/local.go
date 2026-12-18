package deployscheduler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/ratcker/OpenPage-n/engine/internal/validate"
	generator "github.com/ratcker/OpenPage-n/engine/manifest-generator"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
)

// localCluster publishes the same approved snapshots as GitOps, directly to the
// disposable K3s cluster. It must only be configured with the local kubeconfig.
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
}

type localRelease struct {
	namespace *unstructured.Unstructured
	objects   []*unstructured.Unstructured
}

func localManifests(id string, manifests []generator.Manifest) (localRelease, error) {
	var release localRelease
	if !validate.UUID(id) {
		return release, errors.New("invalid project UUID")
	}
	namespace := "openpage-" + id
	for _, m := range manifests {
		obj := &unstructured.Unstructured{}
		data, err := yaml.ToJSON([]byte(m.Content))
		if err != nil || obj.UnmarshalJSON(data) != nil || obj.GetName() == "" {
			return release, errors.New("invalid local manifest")
		}
		labels := obj.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[localOwner] = id
		obj.SetLabels(labels)
		if obj.GetKind() == "Namespace" {
			if obj.GetAPIVersion() != "v1" || obj.GetName() != namespace || labels["openpage/project-id"] != id || release.namespace != nil {
				return release, errors.New("incorrect project namespace")
			}
			release.namespace = obj
			continue
		}
		switch obj.GetKind() {
		case "HTTPRoute":
			if err := localIngress(obj); err != nil {
				return release, err
			}
		case "PersistentVolumeClaim":
			if err := unstructured.SetNestedField(obj.Object, "local-path", "spec", "storageClassName"); err != nil {
				return release, errors.New("invalid project storage claim")
			}
		}
		resource, known := localResources[obj.GetKind()]
		if !known || obj.GetAPIVersion() != resource.GroupVersion().String() || obj.GetNamespace() != namespace {
			return release, errors.New("unexpected local manifest type or namespace")
		}
		// Hash the actual K3s spec before Kubernetes fills defaulted fields.
		spec, err := obj.MarshalJSON()
		if err != nil {
			return release, errors.New("cannot serialize local resource")
		}
		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[manifestHash] = fmt.Sprintf("%x", sha256.Sum256(spec))
		obj.SetAnnotations(annotations)
		release.objects = append(release.objects, obj)
	}
	if release.namespace == nil || len(release.objects) == 0 {
		return release, errors.New("incomplete project release")
	}
	return release, nil
}

// The chart sends each prefix unchanged to a single Service. Preserve the path,
// host and port when using Traefik instead of the production Gateway.
func localIngress(route *unstructured.Unstructured) error {
	hosts, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
	rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	if len(hosts) != 1 || len(rules) == 0 {
		return errors.New("invalid project route")
	}
	var paths []any
	for _, item := range rules {
		rule, _ := item.(map[string]any)
		matches, _, _ := unstructured.NestedSlice(rule, "matches")
		refs, _, _ := unstructured.NestedSlice(rule, "backendRefs")
		if len(matches) != 1 || len(refs) != 1 {
			return errors.New("expected one match and backend per project route")
		}
		match, _ := matches[0].(map[string]any)
		ref, _ := refs[0].(map[string]any)
		path, _, _ := unstructured.NestedString(match, "path", "value")
		kind, _, _ := unstructured.NestedString(match, "path", "type")
		if kind != "PathPrefix" || path == "" || ref["name"] == nil || ref["port"] == nil {
			return errors.New("unsupported local route")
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
		return nil, errors.New("could not check local namespace")
	}
	if ns.GetUID() == "" || ns.GetName() != name || ns.GetLabels()["openpage/project-id"] != id || ns.GetLabels()[localOwner] != id {
		return nil, errors.New("local namespace ownership mismatch")
	}
	return ns, nil
}

func (c localCluster) Write(ctx context.Context, id string, manifests []generator.Manifest) error {
	ok, err := c.reconcile(ctx, id, manifests, true)
	if err == nil && !ok {
		return errors.New("Kubernetes did not confirm the entire local release")
	}
	return err
}

func (c localCluster) MatchesRemote(ctx context.Context, id string, manifests []generator.Manifest) (bool, error) {
	return c.reconcile(ctx, id, manifests, false)
}

// Replays after an interrupted apply must check the full set, including
// resources removed from a previous snapshot. Only prune our own objects.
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
			return false, fmt.Errorf("create local namespace: %s", apierrors.ReasonForError(err))
		}
	}
	if ns.GetDeletionTimestamp() != nil {
		return false, errors.New("project namespace is terminating")
	}
	desired := make(map[string]string)
	for _, obj := range release.objects {
		kind, name := obj.GetKind(), obj.GetName()
		desired[kind+"/"+name] = obj.GetAnnotations()[manifestHash]
		if apply {
			resource := c.client.Resource(localResources[kind]).Namespace(ns.GetName())
			_, err := resource.Apply(ctx, name, obj, metav1.ApplyOptions{FieldManager: "openpage-local"})
			if err != nil {
				return false, fmt.Errorf("apply %s/%s: %s", kind, name, apierrors.ReasonForError(err))
			}
		}
	}
	for kind, gvr := range localResources {
		resource := c.client.Resource(gvr).Namespace(ns.GetName())
		list, err := resource.List(ctx, metav1.ListOptions{LabelSelector: localOwner + "=" + id})
		if err != nil {
			return false, fmt.Errorf("list local %s: %s", kind, apierrors.ReasonForError(err))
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
				continue // Keep data until the project itself is deleted.
			}
			if !apply {
				return false, nil
			}
			uid := obj.GetUID()
			if obj.GetLabels()[localOwner] != id || uid == "" {
				return false, errors.New("local resource ownership mismatch")
			}
			err := resource.Delete(ctx, obj.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
			if err != nil && !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("prune %s: %s", key, apierrors.ReasonForError(err))
			}
		}
	}
	return len(desired) == 0, nil
}

func (c localCluster) runStep(ctx context.Context, id, step string) (bool, error) {
	if !validate.UUID(id) {
		return false, errors.New("invalid project UUID")
	}
	switch step {
	case "gitops", "argocd", "ghcr":
		// None of these external services participate in a local release.
		// Local registry data lives in the development stack's volume.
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
					return false, errors.New("could not delete local namespace")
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
		return false, errors.New("unknown cleanup step")
	}
}
