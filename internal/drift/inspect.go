package drift

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// kubernetesType is how the drift report names the objects of one resource type of the
// Kubernetes provider: the resource as kubectl names it, the kind, and whether the object
// is in a namespace.
type kubernetesType struct {
	resource, kind string
	namespaced     bool
}

// kubernetesTypes are the resource types of the Kubernetes provider whose objects a drift
// check reads. The older names without _v1 are the same objects.
var kubernetesTypes = map[string]kubernetesType{
	"kubernetes_namespace_v1":       {"namespace", "Namespace", false},
	"kubernetes_secret_v1":          {"secret", "Secret", true},
	"kubernetes_config_map_v1":      {"configmap", "ConfigMap", true},
	"kubernetes_service_v1":         {"service", "Service", true},
	"kubernetes_service_account_v1": {"serviceaccount", "ServiceAccount", true},
	"kubernetes_deployment_v1":      {"deployment.apps", "Deployment", true},
	"kubernetes_stateful_set_v1":    {"statefulset.apps", "StatefulSet", true},
	"kubernetes_daemon_set_v1":      {"daemonset.apps", "DaemonSet", true},
	"kubernetes_job_v1":             {"job.batch", "Job", true},
	"kubernetes_cron_job_v1":        {"cronjob.batch", "CronJob", true},
	"kubernetes_persistent_volume_claim_v1": {"persistentvolumeclaim", "PersistentVolumeClaim",
		true},
	"kubernetes_persistent_volume_v1": {"persistentvolume", "PersistentVolume", false},
	"kubernetes_storage_class_v1":     {"storageclass.storage.k8s.io", "StorageClass", false},
	"kubernetes_role_v1":              {"role.rbac.authorization.k8s.io", "Role", true},
	"kubernetes_role_binding_v1": {"rolebinding.rbac.authorization.k8s.io", "RoleBinding",
		true},
	"kubernetes_cluster_role_v1": {"clusterrole.rbac.authorization.k8s.io", "ClusterRole",
		false},
	"kubernetes_cluster_role_binding_v1": {"clusterrolebinding.rbac.authorization.k8s.io",
		"ClusterRoleBinding", false},
	"kubernetes_network_policy_v1": {"networkpolicy.networking.k8s.io", "NetworkPolicy", true},
	"kubernetes_pod_disruption_budget_v1": {"poddisruptionbudget.policy",
		"PodDisruptionBudget", true},
}

// secretResource is the resource of a Secret, as kubectl names it.
const secretResource = "secret"

// readableName is the name of an object that a drift check reads: a DNS subdomain, or a
// name with a colon such as the name of a ClusterRole of the system. It never starts with
// "-", so it is never a flag of kubectl.
var readableName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.:]{0,251}[a-z0-9])?$`)

// kindOf returns the kind of the object of a resource type, and false for a type whose
// objects a drift check does not read.
func kindOf(resourceType string) (kubernetesType, bool) {
	known, found := kubernetesTypes[strings.TrimSuffix(resourceType, "_v1")+"_v1"]
	return known, found
}

// kindOfResource returns the kind of a resource as kubectl names it, such as Secret.
func kindOfResource(resource string) string {
	for _, known := range kubernetesTypes {
		if known.resource == resource {
			return known.kind
		}
	}
	return resource
}

// stateResource is one resource of the prior state of a plan.
type stateResource struct {
	Address string         `json:"address"`
	Mode    string         `json:"mode"`
	Type    string         `json:"type"`
	Values  map[string]any `json:"values"`
}

type stateModule struct {
	Resources    []stateResource `json:"resources"`
	ChildModules []stateModule   `json:"child_modules"`
}

type priorState struct {
	PriorState struct {
		Values struct {
			RootModule stateModule `json:"root_module"`
		} `json:"values"`
	} `json:"prior_state"`
}

// stateResources returns the managed resources of the prior state of a plan JSON.
func stateResources(planJSON []byte) ([]stateResource, error) {
	var plan priorState
	if err := json.Unmarshal(planJSON, &plan); err != nil {
		return nil, fmt.Errorf("decode the prior state of the plan: %w", err)
	}
	resources := []stateResource{}
	modules := []stateModule{plan.PriorState.Values.RootModule}
	for len(modules) > 0 {
		module := modules[0]
		modules = append(modules[1:], module.ChildModules...)
		for _, r := range module.Resources {
			if r.Mode == "managed" {
				resources = append(resources, r)
			}
		}
	}
	return resources, nil
}

// metadata returns the first metadata block of the values of a Kubernetes resource.
func metadata(values map[string]any) map[string]any {
	blocks, _ := values["metadata"].([]any)
	if len(blocks) == 0 {
		return map[string]any{}
	}
	block, _ := blocks[0].(map[string]any)
	return block
}

// stringMap returns a map of strings of a metadata block, such as its labels.
func stringMap(block map[string]any, field string) map[string]string {
	values := map[string]string{}
	raw, _ := block[field].(map[string]any)
	for key, value := range raw {
		values[key], _ = value.(string)
	}
	return values
}

// ObjectsOfState returns the Kubernetes objects of the prior state of a plan JSON that a
// drift check reads, each with the address of its resource.
func ObjectsOfState(planJSON []byte) ([]jobspec.Object, error) {
	resources, err := stateResources(planJSON)
	if err != nil {
		return nil, err
	}
	objects := []jobspec.Object{}
	for _, r := range resources {
		known, found := kindOf(r.Type)
		if !found {
			continue
		}
		meta := metadata(r.Values)
		name, _ := meta["name"].(string)
		namespace, _ := meta["namespace"].(string)
		if !known.namespaced {
			namespace = ""
		}
		objects = append(objects, jobspec.Object{Address: r.Address,
			ObjectRef: jobspec.ObjectRef{Resource: known.resource, Namespace: namespace,
				Name: name}})
	}
	return objects, nil
}

// ReadArgs returns the arguments of the kubectl command that prints the metadata of an
// object and nothing else of it: never the data of a Secret. It refuses a name that is
// not a Kubernetes name, so a name is never a flag.
func ReadArgs(ref jobspec.ObjectRef) ([]string, error) {
	if !readableName.MatchString(ref.Name) ||
		(ref.Namespace != "" && !objectName.MatchString(ref.Namespace)) {
		return nil, fmt.Errorf("the object %s %q in %q has no Kubernetes name", ref.Resource,
			ref.Name, ref.Namespace)
	}
	if !slices.Contains(knownResources(), ref.Resource) {
		return nil, fmt.Errorf("a drift check does not read the resource %q", ref.Resource)
	}
	args := []string{"get", ref.Resource, ref.Name, "-o", "jsonpath={.metadata}"}
	if ref.Namespace != "" {
		args = append(args, "-n", ref.Namespace)
	}
	return args, nil
}

func knownResources() []string {
	resources := []string{}
	for _, known := range kubernetesTypes {
		resources = append(resources, known.resource)
	}
	return resources
}

// objectMetadata is the part of the metadata of an object that a drift check keeps.
type objectMetadata struct {
	Labels        map[string]string `json:"labels"`
	Annotations   map[string]string `json:"annotations"`
	ManagedFields []struct {
		Manager   string         `json:"manager"`
		Operation string         `json:"operation"`
		Time      string         `json:"time"`
		FieldsV1  map[string]any `json:"fieldsV1"`
	} `json:"managedFields"`
}

// ParseRead returns the object from what the read of ReadArgs printed. A read that failed
// gives an object with the reason, or Missing when the object does not exist.
func ParseRead(object jobspec.Object, printed []byte, readErr error) jobspec.Object {
	if readErr != nil {
		if strings.Contains(string(printed), "NotFound") {
			object.Missing = true
			return object
		}
		object.Failure = strings.TrimSpace(fmt.Sprintf("%v: %s", readErr,
			firstLine(string(printed))))
		return object
	}
	var meta objectMetadata
	if err := json.Unmarshal(printed, &meta); err != nil {
		object.Failure = fmt.Sprintf("decode the metadata: %v", err)
		return object
	}
	object.Labels = meta.Labels
	for key := range meta.Annotations {
		object.AnnotationKeys = append(object.AnnotationKeys, key)
	}
	slices.Sort(object.AnnotationKeys)
	for _, entry := range meta.ManagedFields {
		fields := []string{}
		flattenFields("", entry.FieldsV1, &fields)
		slices.Sort(fields)
		object.Managers = append(object.Managers, jobspec.FieldManager{Manager: entry.Manager,
			Operation: entry.Operation, Time: entry.Time, Fields: fields})
	}
	return object
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

// flattenFields turns the fieldsV1 of a managedFields entry into the paths of its leaves,
// such as metadata.labels.team for {"f:metadata":{"f:labels":{"f:team":{}}}}. A key of a
// list item ("k:{...}") stays as it is.
func flattenFields(prefix string, fields map[string]any, into *[]string) {
	for key, child := range fields {
		if key == "." {
			continue
		}
		name := strings.TrimPrefix(key, "f:")
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		children, _ := child.(map[string]any)
		if len(children) == 0 || (len(children) == 1 && children["."] != nil) {
			*into = append(*into, path)
			continue
		}
		flattenFields(path, children, into)
	}
}
