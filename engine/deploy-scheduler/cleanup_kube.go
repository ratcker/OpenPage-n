package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

var (
	applications           = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	namespaces             = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	persistentVolumes      = schema.GroupVersionResource{Version: "v1", Resource: "persistentvolumes"}
	persistentVolumeClaims = schema.GroupVersionResource{Version: "v1", Resource: "persistentvolumeclaims"}
	csiAttachments         = schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "volumeattachments"}
)

const (
	argoNamespace     = "argocd"
	longhornNamespace = "longhorn-system"
	longhornDriver    = "driver.longhorn.io"
)

func longhorn(resource string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "longhorn.io", Version: "v1beta2", Resource: resource}
}

type kubeCleaner struct {
	client   dynamic.Interface
	stateDir string
}

type storageInventory struct {
	NamespaceUID types.UID       `json:"namespace_uid"`
	PVs          map[string]bool `json:"persistent_volumes"`
	Volumes      map[string]bool `json:"longhorn_volumes"`
}

func (k kubeCleaner) applicationGone(ctx context.Context, id string) (bool, error) {
	_, err := k.client.Resource(applications).Namespace(argoNamespace).Get(ctx, "openpage-"+id, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, errors.New("could not check Argo CD Application")
	}
	return false, nil
}

func (k kubeCleaner) cleanNamespace(ctx context.Context, id string) (bool, error) {
	name := "openpage-" + id
	target := k.client.Resource(namespaces)
	ns, err := target.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return false, errors.New("could not check project namespace")
	}
	exists := err == nil
	if exists && (ns.GetName() != name || ns.GetUID() == "" || ns.GetLabels()["openpage/project-id"] != id) {
		return false, errors.New("Kubernetes did not confirm namespace identity")
	}

	file := cleanupFile(id)
	inventory, err := loadInventory(k.stateDir, file)
	if err != nil {
		return false, err
	}
	first := inventory == nil
	if first {
		inventory = &storageInventory{PVs: map[string]bool{}, Volumes: map[string]bool{}}
		if exists {
			inventory.NamespaceUID = ns.GetUID()
		}
	}
	if exists && inventory.NamespaceUID != ns.GetUID() {
		return false, errors.New("project namespace UID changed during cleanup")
	}

	before := len(inventory.PVs) + len(inventory.Volumes)
	live, err := k.collectStorage(ctx, name, exists, inventory)
	if err != nil {
		return false, err
	}
	shouldDelete := exists && ns.GetDeletionTimestamp() == nil
	if first || shouldDelete || before != len(inventory.PVs)+len(inventory.Volumes) {
		// Сохраняем идентификаторы до удаления namespace, когда ещё видны PVC.
		if err := saveState(k.stateDir, file, inventory); err != nil {
			return false, errors.New("could not save storage inventory")
		}
	}
	if exists {
		if shouldDelete {
			uid := inventory.NamespaceUID
			err := target.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
			if err != nil && !apierrors.IsNotFound(err) {
				return false, errors.New("could not request project namespace deletion")
			}
		}
		return false, nil
	}
	if live {
		return false, nil
	}
	return k.storageDependentsGone(ctx, inventory)
}

func (k kubeCleaner) collectStorage(ctx context.Context, namespace string, exists bool, inventory *storageInventory) (bool, error) {
	live := false
	err := listObjects(ctx, k.client.Resource(persistentVolumeClaims).Namespace(namespace), func(pvc *unstructured.Unstructured) {
		live = true
		if uid := pvc.GetUID(); uid != "" {
			// CSI может успеть создать том до появления связанного PV.
			name := "pvc-" + string(uid)
			inventory.PVs[name] = true
			inventory.Volumes[name] = true
		}
	})
	if err != nil && (exists || !apierrors.IsNotFound(err)) {
		return false, errors.New("could not list project PVCs")
	}
	err = listObjects(ctx, k.client.Resource(persistentVolumes), func(pv *unstructured.Unstructured) {
		name := pv.GetName()
		if field(pv, "spec", "claimRef", "namespace") != namespace {
			live = live || inventory.PVs[name]
			return
		}
		live = true
		inventory.PVs[name] = true
		if handle := field(pv, "spec", "csi", "volumeHandle"); handle != "" && field(pv, "spec", "csi", "driver") == longhornDriver {
			inventory.Volumes[handle] = true
		}
	})
	if err != nil {
		return false, errors.New("could not list persistent volumes")
	}
	err = listObjects(ctx, k.client.Resource(longhorn("volumes")).Namespace(longhornNamespace), func(volume *unstructured.Unstructured) {
		name := volume.GetName()
		if field(volume, "status", "kubernetesStatus", "namespace") == namespace ||
			inventory.PVs[field(volume, "status", "kubernetesStatus", "pvName")] {
			inventory.Volumes[name] = true
		}
		live = live || inventory.Volumes[name]
	})
	if err != nil {
		return false, errors.New("could not list Longhorn volumes")
	}
	return live, nil
}

func (k kubeCleaner) storageDependentsGone(ctx context.Context, inventory *storageInventory) (bool, error) {
	found := false
	if len(inventory.PVs) != 0 {
		err := listObjects(ctx, k.client.Resource(csiAttachments), func(a *unstructured.Unstructured) {
			found = found || inventory.PVs[field(a, "spec", "source", "persistentVolumeName")]
		})
		if err != nil {
			return false, errors.New("could not list Kubernetes volume attachments")
		}
	}
	if found || len(inventory.Volumes) == 0 {
		return !found, nil
	}
	for _, spec := range []struct {
		resource, volumeField string
	}{
		{"engines", "volumeName"}, {"replicas", "volumeName"}, {"volumeattachments", "volume"},
		{"snapshots", "volume"}, {"sharemanagers", ""},
	} {
		err := listObjects(ctx, k.client.Resource(longhorn(spec.resource)).Namespace(longhornNamespace), func(obj *unstructured.Unstructured) {
			volume := obj.GetName()
			if spec.volumeField != "" {
				volume = field(obj, "spec", spec.volumeField)
			}
			found = found || inventory.Volumes[volume]
		})
		if err != nil {
			return false, fmt.Errorf("could not list Longhorn %s", spec.resource)
		}
		if found {
			return false, nil
		}
	}
	return true, nil
}

func listObjects(ctx context.Context, resource dynamic.ResourceInterface, visit func(*unstructured.Unstructured)) error {
	options := metav1.ListOptions{Limit: 100}
	for {
		page, err := resource.List(ctx, options)
		if err != nil {
			return err
		}
		for i := range page.Items {
			visit(&page.Items[i])
		}
		options.Continue = page.GetContinue()
		if options.Continue == "" {
			return nil
		}
	}
}

func field(obj *unstructured.Unstructured, path ...string) string {
	value, _, _ := unstructured.NestedString(obj.Object, path...)
	return value
}

func cleanupFile(id string) string { return "cleanup-" + id + ".json" }

func loadInventory(dir, name string) (*storageInventory, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("could not read storage inventory")
	}
	defer f.Close()
	var inventory storageInventory
	decoder := json.NewDecoder(io.LimitReader(f, 1<<20))
	if decoder.Decode(&inventory) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		inventory.PVs == nil || inventory.Volumes == nil {
		return nil, errors.New("invalid storage inventory")
	}
	return &inventory, nil
}
