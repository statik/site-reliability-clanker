package kubetest

import "fmt"

// Owner names the controller of an object.
type Owner struct {
	APIVersion string
	Kind       string
	Name       string
}

func metadata(namespace, name string, owner *Owner) map[string]any {
	meta := map[string]any{"name": name}
	if namespace != "" {
		meta["namespace"] = namespace
	}
	if owner != nil {
		meta["ownerReferences"] = []any{map[string]any{"apiVersion": owner.APIVersion,
			"kind": owner.Kind, "name": owner.Name, "controller": true}}
	}
	return meta
}

// Pod returns the path and the object of a running pod. claim names the claim that it
// mounts, or is "".
func Pod(namespace, name, claim string, owner *Owner) (string, map[string]any) {
	volumes := []any{map[string]any{"name": "config", "configMap": map[string]any{
		"name": "config"}}}
	if claim != "" {
		volumes = append(volumes, map[string]any{"name": "shared",
			"persistentVolumeClaim": map[string]any{"claimName": claim}})
	}
	return "/api/v1/namespaces/" + namespace + "/pods/" + name, map[string]any{
		"metadata": metadata(namespace, name, owner),
		"spec":     map[string]any{"nodeName": "node-1", "volumes": volumes},
		"status":   map[string]any{"phase": "Running"},
	}
}

// Controller returns the path and the object of a ReplicaSet, a Deployment, a Job or a
// CronJob.
func Controller(kind, namespace, name string, owner *Owner) (string, map[string]any) {
	return pathOf(kind, namespace, name), map[string]any{
		"metadata": metadata(namespace, name, owner)}
}

// pathOf returns the path of an object of a controller kind.
func pathOf(kind, namespace, name string) string {
	format := controllers[kind]
	if format == "" {
		panic("kubetest has no path for the kind " + kind)
	}
	return fmt.Sprintf(format, namespace, name)
}

// Service returns the path and the object of a Service of a type.
func Service(namespace, name, kind string) (string, map[string]any) {
	return "/api/v1/namespaces/" + namespace + "/services/" + name, map[string]any{
		"metadata": metadata(namespace, name, nil),
		"spec":     map[string]any{"type": kind},
	}
}

// Volume returns the path and the object of a PersistentVolume with a reclaim policy and a
// phase, bound to a claim. A Released volume with the policy Delete goes after Grace
// requests, as the CSI driver deletes it.
func Volume(name, policy, phase, claimNamespace, claimName string) (string, map[string]any) {
	return "/api/v1/persistentvolumes/" + name, map[string]any{
		"metadata": metadata("", name, nil),
		"spec": map[string]any{"persistentVolumeReclaimPolicy": policy,
			"claimRef": map[string]any{"namespace": claimNamespace, "name": claimName}},
		"status": map[string]any{"phase": phase},
	}
}

// Claim returns the path and the object of a PersistentVolumeClaim with labels.
func Claim(namespace, name string, labels map[string]string) (string, map[string]any) {
	meta := metadata(namespace, name, nil)
	values := map[string]any{}
	for key, value := range labels {
		values[key] = value
	}
	meta["labels"] = values
	return "/api/v1/namespaces/" + namespace + "/persistentvolumeclaims/" + name,
		map[string]any{"metadata": meta}
}

// Stuck gives the object a finalizer that nothing removes, so a deletion never ends.
func Stuck(object map[string]any) map[string]any {
	object["metadata"].(map[string]any)["finalizers"] = []any{"example.com/hold"}
	return object
}

// StorageClass returns the path and the object of a StorageClass with a provisioner.
func StorageClass(name, provisioner string) (string, map[string]any) {
	return "/apis/storage.k8s.io/v1/storageclasses/" + name, map[string]any{
		"metadata": metadata("", name, nil), "provisioner": provisioner}
}

// WithClass returns a function that gives a volume or a claim the storageClassName class:
// WithClass("gp2")(Volume(...)).
func WithClass(class string) func(string, map[string]any) (string, map[string]any) {
	return func(path string, object map[string]any) (string, map[string]any) {
		spec, found := object["spec"].(map[string]any)
		if !found {
			spec = map[string]any{}
			object["spec"] = spec
		}
		spec["storageClassName"] = class
		return path, object
	}
}
