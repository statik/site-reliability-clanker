package drift

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
)

// The fields of a difference.
const (
	FieldLabel      = "label"
	FieldAnnotation = "annotation"
	FieldSecret     = "secret"
	FieldAttribute  = "attribute"
	FieldObject     = "object"
	FieldOutput     = "output"
)

// KeepLayer is the layer whose namespaces keep labels and annotations of the rules.
const KeepLayer = "40-platform"

// namespaceKind is the kind of a namespace, the one object that keeps labels.
const namespaceKind = "Namespace"

// providerManager is the field manager of the Kubernetes provider of OpenTofu: the fields
// that it wrote are the code, not a change.
const providerManager = "HashiCorp"

// Difference is one line of a drift report.
type Difference struct {
	// ID names the difference in the report, for Keep this change.
	ID        string `json:"id"`
	Layer     string `json:"layer"`
	Address   string `json:"address,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	// Field is one of the Field constants, and Key the label, annotation or output.
	Field string `json:"field"`
	Key   string `json:"key,omitempty"`
	// Environment is the value in the environment, and Code the value in the code. Each is
	// empty when the key is not there. An annotation has no value in the report: it can
	// hold a copy of the data of a Secret.
	Environment string `json:"environment,omitempty"`
	Code        string `json:"code,omitempty"`
	// Detail is the line of the plan for a change of another attribute.
	Detail string `json:"detail,omitempty"`
	// ChangedBy are the field managers that wrote the field, from managedFields, without
	// the provider of OpenTofu.
	ChangedBy []string `json:"changed_by,omitempty"`
	// Owner, Reason and WorkItem are those of the delegation of a delegated difference.
	Owner    string `json:"owner,omitempty"`
	Reason   string `json:"reason,omitempty"`
	WorkItem string `json:"work_item,omitempty"`
	// Keepable is true when Keep this change can write the difference into the code.
	Keepable bool `json:"keepable,omitempty"`
}

// Report is the drift report of one drift check.
type Report struct {
	Env      string `json:"env"`
	WorkItem string `json:"work_item"`
	Commit   string `json:"commit"`
	// Unexpected are the differences of the plans: the reconciliation undoes them.
	Unexpected []Difference `json:"unexpected"`
	// Delegated are the keys and Secrets in the environment that another tool owns. The
	// plans do not change them.
	Delegated []Difference `json:"delegated"`
	// Notes say what the check could not read, such as the field managers of an object.
	Notes []string `json:"notes,omitempty"`
}

// LayerPlan is the plan of one layer of a drift check with the objects that its job read.
type LayerPlan struct {
	Layer    string
	PlanJSON []byte
	Facts    planfacts.Facts
	Objects  []jobspec.Object
}

// Classify writes the report of the plans of a drift check with the rules of the
// environment at the commit of the check.
func Classify(rules Rules, plans []LayerPlan) (Report, error) {
	report := Report{Unexpected: []Difference{}, Delegated: []Difference{}}
	for _, plan := range plans {
		changes, err := planChanges(plan)
		if err != nil {
			return Report{}, fmt.Errorf("plan of %s: %w", plan.Layer, err)
		}
		report.Unexpected = append(report.Unexpected, changes...)
		delegated, notes, err := delegatedIn(rules, plan)
		if err != nil {
			return Report{}, fmt.Errorf("plan of %s: %w", plan.Layer, err)
		}
		report.Delegated = append(report.Delegated, delegated...)
		report.Notes = append(report.Notes, notes...)
	}
	for i := range report.Unexpected {
		report.Unexpected[i].ID = fmt.Sprintf("u%d", i+1)
	}
	for i := range report.Delegated {
		report.Delegated[i].ID = fmt.Sprintf("d%d", i+1)
	}
	return report, nil
}

// resourceChange is one change of a plan JSON with the values before and after.
type resourceChange struct {
	Address string `json:"address"`
	Type    string `json:"type"`
	Change  struct {
		Actions []string       `json:"actions"`
		Before  map[string]any `json:"before"`
		After   map[string]any `json:"after"`
	} `json:"change"`
}

// planChanges returns the differences of the plan of one layer.
func planChanges(plan LayerPlan) ([]Difference, error) {
	var parsed struct {
		ResourceChanges []resourceChange `json:"resource_changes"`
	}
	if err := json.Unmarshal(plan.PlanJSON, &parsed); err != nil {
		return nil, fmt.Errorf("decode the plan: %w", err)
	}
	details := map[string]planfacts.ResourceChange{}
	for _, rc := range plan.Facts.Resources {
		details[rc.Address] = rc
	}
	differences := []Difference{}
	for _, rc := range parsed.ResourceChanges {
		facts, changed := details[rc.Address]
		if !changed {
			continue
		}
		differences = append(differences, resourceDifferences(plan, rc, facts)...)
	}
	for _, name := range plan.Facts.Outputs {
		differences = append(differences, Difference{Layer: plan.Layer, Field: FieldOutput,
			Key: name, Detail: "the output " + name + " differs from the code"})
	}
	return differences, nil
}

// resourceDifferences returns the differences of one changed resource: each label and
// annotation of a Kubernetes object, and each line of the plan for another attribute.
func resourceDifferences(plan LayerPlan, rc resourceChange,
	facts planfacts.ResourceChange) []Difference {
	base := Difference{Layer: plan.Layer, Address: rc.Address, Kind: rc.Type}
	known, isKubernetes := kindOf(rc.Type)
	var object jobspec.Object
	if isKubernetes {
		meta := metadata(rc.Change.Before)
		if len(meta) == 0 {
			meta = metadata(rc.Change.After)
		}
		base.Kind = known.kind
		base.Name, _ = meta["name"].(string)
		base.Namespace, _ = meta["namespace"].(string)
		object = objectAt(plan.Objects, rc.Address)
	}
	if facts.Action != planfacts.Update {
		base.Field, base.Detail = FieldObject, objectDetail(facts.Action)
		base.Detail += detailsText(facts.Details)
		return []Difference{base}
	}
	differences := []Difference{}
	if isKubernetes {
		differences = append(differences, metadataDifferences(base, rc, object)...)
	}
	for _, line := range facts.Details {
		d := base
		d.Field, d.Detail = FieldAttribute, line
		d.ChangedBy = attributeManagers(object, line)
		differences = append(differences, d)
	}
	if len(differences) == 0 {
		d := base
		d.Field, d.Detail = FieldAttribute, "an attribute differs from the code; see the plan"
		differences = append(differences, d)
	}
	return differences
}

func objectDetail(action planfacts.Action) string {
	switch action {
	case planfacts.Create:
		return "the object is not in the environment; the code makes it"
	case planfacts.Destroy:
		return "the object is in the environment and not in the code; the plan destroys it"
	case planfacts.Replace:
		return "the plan replaces the object"
	}
	return "the plan changes the object"
}

func detailsText(details []string) string {
	if len(details) == 0 {
		return ""
	}
	return ": " + strings.Join(details, "; ")
}

// metadataDifferences returns a difference for each label and annotation whose value in
// the environment (before) is not the value of the code (after).
func metadataDifferences(base Difference, rc resourceChange, object jobspec.Object) []Difference {
	before, after := metadata(rc.Change.Before), metadata(rc.Change.After)
	differences := []Difference{}
	for _, field := range []string{FieldLabel, FieldAnnotation} {
		attribute := field + "s"
		env, code := stringMap(before, attribute), stringMap(after, attribute)
		for _, key := range slices.Sorted(maps.Keys(unionKeys(env, code))) {
			if env[key] != code[key] {
				differences = append(differences, keyDifference(base, field, key, env, code,
					object))
			}
		}
	}
	return differences
}

// keyDifference returns the difference of one label or annotation key. The value of an
// annotation of a namespace is in it, for Keep this change; an annotation of another object
// can hold a copy of its data.
func keyDifference(base Difference, field, key string, env, code map[string]string,
	object jobspec.Object) Difference {
	d := base
	d.Field, d.Key = field, key
	if field == FieldLabel || base.Kind == namespaceKind {
		d.Environment, d.Code = env[key], code[key]
	}
	d.ChangedBy = managersOf(object, "metadata."+field+"s."+key)
	_, inEnvironment := env[key]
	d.Keepable = base.Kind == namespaceKind && base.Layer == KeepLayer && inEnvironment &&
		!strings.HasPrefix(key, reservedPrefix)
	return d
}

func unionKeys(a, b map[string]string) map[string]bool {
	keys := map[string]bool{}
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	return keys
}

// objectAt returns the object that the job read for the resource at the address.
func objectAt(objects []jobspec.Object, address string) jobspec.Object {
	for _, object := range objects {
		if object.Address == address {
			return object
		}
	}
	return jobspec.Object{}
}

// managersOf returns the field managers, other than the provider, that wrote the field at
// the path.
func managersOf(object jobspec.Object, path string) []string {
	return managersWhere(object, func(field string) bool { return field == path })
}

// attributeManagers returns the field managers, other than the provider, that wrote a field
// of the attribute of a line of the plan, such as data for "data: (sensitive value
// changes)" or data.retention_days for "data.retention_days: 7 → 1". For a field below
// spec it names the managers of any field of spec: the plan and Kubernetes name the fields
// of a pod template differently.
func attributeManagers(object jobspec.Object, line string) []string {
	path, _, _ := strings.Cut(line, ":")
	top, _, _ := strings.Cut(path, ".")
	return managersWhere(object, func(field string) bool {
		return field == path || strings.HasPrefix(field, path+".") ||
			(top == "spec" && strings.HasPrefix(field, "spec."))
	})
}

func managersWhere(object jobspec.Object, wrote func(field string) bool) []string {
	names := []string{}
	for _, m := range object.Managers {
		if m.Manager == providerManager || slices.Contains(names, m.Manager) {
			continue
		}
		if slices.ContainsFunc(m.Fields, wrote) {
			names = append(names, m.Manager)
		}
	}
	return names
}

// delegatedIn returns the delegated keys and Secrets that the job of one layer read: each
// label and annotation of an object that is not in the state and that a delegation
// matches, and each delegated Secret.
func delegatedIn(rules Rules, plan LayerPlan) ([]Difference, []string, error) {
	resources, err := stateResources(plan.PlanJSON)
	if err != nil {
		return nil, nil, err
	}
	state := map[string]map[string]any{}
	for _, r := range resources {
		state[r.Address] = metadata(r.Values)
	}
	differences, notes := []Difference{}, []string{}
	for _, object := range plan.Objects {
		if object.Failure != "" {
			notes = append(notes, fmt.Sprintf("%s: the read of %s %s failed: %s", plan.Layer,
				kindOfResource(object.Resource), objectText(object.ObjectRef), object.Failure))
			continue
		}
		if object.Address == "" {
			differences = append(differences, delegatedSecret(rules, plan.Layer, object)...)
			continue
		}
		differences = append(differences, delegatedKeys(rules, plan.Layer, object,
			state[object.Address])...)
	}
	return differences, notes, nil
}

func objectText(ref jobspec.ObjectRef) string {
	if ref.Namespace == "" {
		return ref.Name
	}
	return ref.Namespace + "/" + ref.Name
}

// delegatedKeys returns the labels and annotations of an object that a delegation owns and
// that are not in its state: the provider ignored them.
func delegatedKeys(rules Rules, layer string, object jobspec.Object,
	state map[string]any) []Difference {
	base := Difference{Layer: layer, Address: object.Address,
		Kind: kindOfResource(object.Resource), Namespace: object.Namespace, Name: object.Name}
	inState := stringMap(state, "labels")
	differences := []Difference{}
	for _, key := range slices.Sorted(maps.Keys(object.Labels)) {
		owner, delegated := rules.LabelOwner(key)
		if _, coded := inState[key]; coded || !delegated {
			continue
		}
		d := withOwner(base, owner)
		d.Field, d.Key, d.Environment = FieldLabel, key, object.Labels[key]
		d.ChangedBy = managersOf(object, "metadata.labels."+key)
		differences = append(differences, d)
	}
	annotated := stringMap(state, "annotations")
	for _, key := range object.AnnotationKeys {
		owner, delegated := rules.AnnotationOwner(key)
		if _, coded := annotated[key]; coded || !delegated {
			continue
		}
		d := withOwner(base, owner)
		d.Field, d.Key = FieldAnnotation, key
		d.ChangedBy = managersOf(object, "metadata.annotations."+key)
		differences = append(differences, d)
	}
	return differences
}

// delegatedSecret returns the line of a Secret that another tool supplies.
func delegatedSecret(rules Rules, layer string, object jobspec.Object) []Difference {
	owner, delegated := rules.SecretOwner(object.Namespace, object.Name)
	if object.Resource != secretResource || !delegated {
		return nil
	}
	d := withOwner(Difference{Layer: layer, Kind: "Secret", Namespace: object.Namespace,
		Name: object.Name, Field: FieldSecret}, owner)
	d.Environment = "present"
	if object.Missing {
		d.Environment = "missing"
		d.Detail = fmt.Sprintf("the Secret does not exist: %s has not written it yet",
			owner.Owner)
	}
	d.ChangedBy = managersWhere(object, func(field string) bool {
		return field == "data" || strings.HasPrefix(field, "data.")
	})
	return []Difference{d}
}

func withOwner(d Difference, owner Delegation) Difference {
	d.Owner, d.Reason, d.WorkItem = owner.Owner, owner.Reason, owner.WorkItem
	return d
}

// SecretsToRead returns the delegated Secrets, which a drift check reads with the objects of
// the layer that would make them.
func (r Rules) SecretsToRead() []jobspec.ObjectRef {
	refs := []jobspec.ObjectRef{}
	for _, d := range r.Delegate {
		for _, secret := range d.Secrets {
			namespace, name, _ := strings.Cut(secret, "/")
			refs = append(refs, jobspec.ObjectRef{Resource: secretResource,
				Namespace: namespace, Name: name})
		}
	}
	return refs
}
