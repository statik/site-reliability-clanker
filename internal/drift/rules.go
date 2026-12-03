// Package drift holds the rules of drift of an environment and the drift report.
//
// The rules are a file of the platform repository, platform/drift/<env>.json. They say which
// changes of the environment the code keeps (the list keep) and which another tool owns (the
// list delegate), such as the labels that a policy engine adds or a Secret that the External
// Secrets Operator writes. Each change of the file is a reviewed pull request. The layers read
// the file (platform/modules/shared/drift): the Kubernetes provider ignores the delegated keys,
// and the platform module merges the kept labels into the namespaces. The core reads it to
// check a pull request and to write the drift report.
package drift

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Dir is the directory of the rules files in the platform repository.
const Dir = "platform/drift/"

// Path returns the path of the rules file of an environment in the platform repository.
func Path(env string) string { return Dir + env + ".json" }

// Rules are the rules of drift of one environment.
type Rules struct {
	// Keep lists the labels and annotations that the code of the platform adds to a namespace.
	Keep []Kept `json:"keep,omitempty"`
	// Delegate lists what another tool owns.
	Delegate []Delegation `json:"delegate,omitempty"`
}

// Record says why an entry exists, who asked for it and in which work item. The approvers of
// that work item are the approvers of the entry: an approval binds to the commit, so the file
// cannot name them.
type Record struct {
	Reason      string `json:"reason"`
	RequestedBy string `json:"requested_by"`
	WorkItem    string `json:"work_item"`
}

// Kept are labels and annotations of one namespace of 40-platform that the code keeps.
type Kept struct {
	Namespace   string            `json:"namespace"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Record
}

// Set keeps a label (field "label") or an annotation (field "annotation") with its value.
func (k *Kept) Set(field, key, value string) {
	values := &k.Labels
	if field == FieldAnnotation {
		values = &k.Annotations
	}
	if *values == nil {
		*values = map[string]string{}
	}
	(*values)[key] = value
}

// Unkeep removes a kept label (field "label") or annotation (field "annotation") of a
// namespace, so that a new entry can keep another value of it. An entry that keeps nothing
// more goes.
func (r *Rules) Unkeep(namespace, field, key string) {
	kept := r.Keep[:0]
	for _, k := range r.Keep {
		if k.Namespace == namespace {
			if field == FieldAnnotation {
				delete(k.Annotations, key)
			} else {
				delete(k.Labels, key)
			}
		}
		if len(k.Labels)+len(k.Annotations) > 0 {
			kept = append(kept, k)
		}
	}
	r.Keep = kept
}

// Delegation says what one other tool owns: the label and annotation keys that match its
// patterns, on every Kubernetes object of 30-data and 40-platform, and the Secrets that it
// supplies in place of the platform, each as "<namespace>/<name>".
type Delegation struct {
	Owner       string   `json:"owner"`
	Labels      []string `json:"labels,omitempty"`
	Annotations []string `json:"annotations,omitempty"`
	Secrets     []string `json:"secrets,omitempty"`
	Record
}

// ErrInvalid means that a rules file breaks a rule of its format.
var ErrInvalid = errors.New("the rules of drift are not valid")

var (
	// labelKey is a Kubernetes label or annotation key: an optional DNS prefix and a name.
	labelKey = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*` +
		`[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	// prefixPattern is every key of one DNS prefix, such as policy.example.com/*.
	prefixPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*` +
		`[a-z0-9])?)*/\*$`)
	labelValue = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?$`)
	objectName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	ownerName  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,61}[a-z0-9])?$`)
	workItemID = regexp.MustCompile(`^WI-[0-9]{4,}$`)
)

// reservedPrefix starts each label and annotation key that the platform sets, such as
// clanker_env and clanker.dev/application. The rules cannot keep or delegate such a key.
const reservedPrefix = "clanker"

// Parse reads a rules file and checks it. Empty text has no rules.
func Parse(text []byte) (Rules, error) {
	var rules Rules
	if len(bytes.TrimSpace(text)) == 0 {
		return rules, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rules); err != nil {
		return Rules{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return rules, rules.Validate()
}

// Encode returns the text of a rules file: JSON with an indent of two spaces.
func (r Rules) Encode() ([]byte, error) {
	text, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode the rules of drift: %w", err)
	}
	return append(text, '\n'), nil
}

// Validate checks each entry, and that no delegated pattern matches a kept key: the code
// would set the key, so the provider would not ignore it.
func (r Rules) Validate() error {
	problems := []string{}
	for i, kept := range r.Keep {
		for _, problem := range kept.problems() {
			problems = append(problems, fmt.Sprintf("keep %d (namespace %q): %s", i+1,
				kept.Namespace, problem))
		}
	}
	for i, d := range r.Delegate {
		for _, problem := range d.problems() {
			problems = append(problems, fmt.Sprintf("delegate %d (owner %q): %s", i+1, d.Owner,
				problem))
		}
	}
	problems = append(problems, r.conflicts()...)
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(problems, "; "))
}

func (rec Record) problems() []string {
	problems := []string{}
	if strings.TrimSpace(rec.Reason) == "" {
		problems = append(problems, "reason is empty: say why")
	}
	if strings.TrimSpace(rec.RequestedBy) == "" {
		problems = append(problems, "requested_by is empty: name the person who asked")
	}
	if !workItemID.MatchString(rec.WorkItem) {
		problems = append(problems, fmt.Sprintf("work_item %q is not a work item such as "+
			"WI-0012", rec.WorkItem))
	}
	return problems
}

func (k Kept) problems() []string {
	problems := k.Record.problems()
	if !objectName.MatchString(k.Namespace) {
		problems = append(problems, "namespace is not a Kubernetes name")
	}
	if len(k.Labels)+len(k.Annotations) == 0 {
		problems = append(problems, "it keeps no label and no annotation")
	}
	for _, key := range slices.Sorted(maps.Keys(k.Labels)) {
		problems = append(problems, keyProblems("label", key)...)
		if !labelValue.MatchString(k.Labels[key]) {
			problems = append(problems, fmt.Sprintf("the value of label %s is not a label "+
				"value", key))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(k.Annotations)) {
		problems = append(problems, keyProblems("annotation", key)...)
	}
	return problems
}

func (d Delegation) problems() []string {
	problems := d.Record.problems()
	if !ownerName.MatchString(d.Owner) {
		problems = append(problems, "owner is not the name of a tool, such as kyverno or "+
			"external-secrets")
	}
	if len(d.Labels)+len(d.Annotations)+len(d.Secrets) == 0 {
		problems = append(problems, "it delegates no label, no annotation and no Secret")
	}
	for _, pattern := range d.Labels {
		problems = append(problems, patternProblems("label", pattern)...)
	}
	for _, pattern := range d.Annotations {
		problems = append(problems, patternProblems("annotation", pattern)...)
	}
	for _, secret := range d.Secrets {
		problems = append(problems, secretProblems(secret)...)
	}
	return problems
}

// keyProblems checks one kept key.
func keyProblems(field, key string) []string {
	if !labelKey.MatchString(key) {
		return []string{fmt.Sprintf("%s %q is not a Kubernetes key", field, key)}
	}
	if strings.HasPrefix(key, reservedPrefix) {
		return []string{fmt.Sprintf("%s %s is a key of the platform", field, key)}
	}
	return nil
}

// patternProblems checks one delegated pattern: an exact key, or every key of one prefix.
func patternProblems(field, pattern string) []string {
	if !labelKey.MatchString(pattern) && !prefixPattern.MatchString(pattern) {
		return []string{fmt.Sprintf("%s pattern %q is neither a key nor a prefix such as "+
			"policy.example.com/*", field, pattern)}
	}
	if strings.HasPrefix(pattern, reservedPrefix) {
		return []string{fmt.Sprintf("%s pattern %s matches keys of the platform", field,
			pattern)}
	}
	return nil
}

// secretProblems checks one delegated Secret. Only the Secret of the inputs of a pack,
// <pack>/<pack>-inputs, can come from another owner: the platform makes the other Secrets
// from values that it needs itself, such as the password of the database role.
func secretProblems(secret string) []string {
	namespace, name, found := strings.Cut(secret, "/")
	if !found || !objectName.MatchString(namespace) || name != namespace+"-inputs" {
		return []string{fmt.Sprintf("secret %q is not the Secret of the inputs of a pack, "+
			"such as connect/connect-inputs: only that Secret can come from another owner",
			secret)}
	}
	return nil
}

// conflicts finds a key that two entries claim: a kept key that a delegation matches, a key
// that two kept entries of one namespace set, and a pattern or a Secret of two delegations.
func (r Rules) conflicts() []string {
	problems := []string{}
	kept := map[string]bool{}
	for _, k := range r.Keep {
		for _, field := range []struct {
			name   string
			values map[string]string
		}{{FieldLabel, k.Labels}, {FieldAnnotation, k.Annotations}} {
			for _, key := range slices.Sorted(maps.Keys(field.values)) {
				id := k.Namespace + " " + field.name + " " + key
				if kept[id] {
					problems = append(problems, fmt.Sprintf("namespace %s keeps %s %s twice",
						k.Namespace, field.name, key))
				}
				kept[id] = true
				if owner, found := r.owner(field.name, key); found {
					problems = append(problems, fmt.Sprintf("%s %s of namespace %s is kept "+
						"and delegated to %s", field.name, key, k.Namespace, owner.Owner))
				}
			}
		}
	}
	return append(problems, r.duplicates()...)
}

// duplicates finds a pattern or a Secret that two delegations name.
func (r Rules) duplicates() []string {
	problems := []string{}
	seen := map[string]string{}
	for _, d := range r.Delegate {
		names := []string{}
		for _, p := range d.Labels {
			names = append(names, "label "+p)
		}
		for _, p := range d.Annotations {
			names = append(names, "annotation "+p)
		}
		for _, s := range d.Secrets {
			names = append(names, "secret "+s)
		}
		for _, name := range names {
			if other, found := seen[name]; found {
				problems = append(problems, fmt.Sprintf("%s is delegated to %s and to %s", name,
					other, d.Owner))
			}
			seen[name] = d.Owner
		}
	}
	return problems
}

// Matches reports whether a delegated pattern matches a key: the same key, or a key of the
// prefix of a pattern that ends in "/*".
func Matches(pattern, key string) bool {
	if prefix, isPrefix := strings.CutSuffix(pattern, "*"); isPrefix {
		return strings.HasPrefix(key, prefix)
	}
	return pattern == key
}

// owner returns the delegation whose patterns of the field ("label" or "annotation") match
// the key.
func (r Rules) owner(field, key string) (Delegation, bool) {
	for _, d := range r.Delegate {
		patterns := d.Labels
		if field == FieldAnnotation {
			patterns = d.Annotations
		}
		if slices.ContainsFunc(patterns, func(p string) bool { return Matches(p, key) }) {
			return d, true
		}
	}
	return Delegation{}, false
}

// LabelOwner returns the delegation that owns a label key.
func (r Rules) LabelOwner(key string) (Delegation, bool) { return r.owner(FieldLabel, key) }

// AnnotationOwner returns the delegation that owns an annotation key.
func (r Rules) AnnotationOwner(key string) (Delegation, bool) {
	return r.owner(FieldAnnotation, key)
}

// SecretOwner returns the delegation that supplies the Secret namespace/name.
func (r Rules) SecretOwner(namespace, name string) (Delegation, bool) {
	for _, d := range r.Delegate {
		if slices.Contains(d.Secrets, namespace+"/"+name) {
			return d, true
		}
	}
	return Delegation{}, false
}

// InputsOwner returns the delegation that supplies the Secret <pack>-inputs of a pack. The
// core then asks for no inputs of the pack, and the platform does not make the Secret.
func (r Rules) InputsOwner(pack string) (Delegation, bool) {
	return r.SecretOwner(pack, pack+"-inputs")
}
