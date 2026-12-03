// Package planfacts reads the facts of an OpenTofu plan from its JSON form: what changes,
// and how. The control plane shows these facts and gives them to the policy. They come
// from the plan, never from a language model.
package planfacts

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// Action is what a plan does to one resource or output. The approval page, the iOS app and
// the policy read the same plan, so they must name an action the same way.
type Action string

// The actions that the core knows, from the list of actions of a change in the plan JSON.
// A Read or a NoOp changes nothing, so the facts leave it out.
const (
	Create Action = "create" // ["create"]
	Update Action = "update" // ["update"]
	// Replace is ["delete","create"], or ["create","delete"] with create_before_destroy.
	Replace Action = "replace"
	Destroy Action = "destroy" // ["delete"]
	Read    Action = "read"    // ["read"]: a data source that is read at apply time
	NoOp    Action = "no-op"   // ["no-op"]
)

// actionLists maps a list of actions of the plan JSON, joined with commas, to its Action.
var actionLists = map[string]Action{
	"create":        Create,
	"update":        Update,
	"delete,create": Replace,
	"create,delete": Replace,
	"delete":        Destroy,
	"read":          Read,
	"no-op":         NoOp,
}

// Classify returns the Action of a list of actions of the plan JSON. A list that is not in
// actionLists is an error, for example ["forget"] of a removed block: the core does not
// apply a plan whose effect it cannot show to the approver.
func Classify(list []string) (Action, error) {
	joined := strings.Join(list, ",")
	action, known := actionLists[joined]
	if !known {
		return "", fmt.Errorf("the plan has the actions [%s], which the core does not know. "+
			"It applies a plan only when each change creates, updates, replaces, destroys or "+
			"reads, or changes nothing", joined)
	}
	return action, nil
}

// Changes reports whether the action changes the resource or the output.
func (a Action) Changes() bool { return a != Read && a != NoOp }

// Destructive reports whether the action destroys the resource, also to replace it.
func (a Action) Destructive() bool { return a == Destroy || a == Replace }

// ResourceChange is one changed resource, taken from the plan JSON.
type ResourceChange struct {
	Address string   `json:"address"`
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	Action  Action   `json:"action"`
	Details []string `json:"details"`
}

// Facts are the numbers and names on the approval page. They come from the plan JSON only.
// No model output can change them.
type Facts struct {
	Add       int              `json:"add"`
	Change    int              `json:"change"`
	Destroy   int              `json:"destroy"`
	Replace   int              `json:"replace"`
	Resources []ResourceChange `json:"resources"`
	Outputs   []string         `json:"outputs"`
	// Warnings are for the approver. The core writes them from the plan and the code of
	// the change, for example when the plan lowers the version of the application across
	// a release that changed the schema of its database.
	Warnings []string `json:"warnings,omitempty"`
}

// HasChanges reports whether the plan changes a resource or an output. A plan that changes
// only outputs must be applied too: the apply writes the outputs into the state, where the
// layers above read them, and the control plane stores them for the plan of the next layer.
func (f Facts) HasChanges() bool {
	return f.Add+f.Change+f.Destroy+f.Replace > 0 || len(f.Outputs) > 0
}

// Destructive returns the resources that the plan destroys or replaces.
func (f Facts) Destructive() []ResourceChange {
	destructive := []ResourceChange{}
	for _, change := range f.Resources {
		if change.Action.Destructive() {
			destructive = append(destructive, change)
		}
	}
	return destructive
}

// count adds one changed resource to the numbers.
func (f *Facts) count(action Action) {
	switch action {
	case Create:
		f.Add++
	case Update:
		f.Change++
	case Destroy:
		f.Destroy++
	case Replace:
		f.Replace++
	case Read, NoOp:
	}
}

type planJSON struct {
	ResourceChanges []struct {
		Address string `json:"address"`
		Type    string `json:"type"`
		Name    string `json:"name"`
		Change  struct {
			Actions         []string       `json:"actions"`
			Before          map[string]any `json:"before"`
			After           map[string]any `json:"after"`
			BeforeSensitive any            `json:"before_sensitive"`
			AfterSensitive  any            `json:"after_sensitive"`
		} `json:"change"`
	} `json:"resource_changes"`
	OutputChanges map[string]struct {
		Actions []string `json:"actions"`
	} `json:"output_changes"`
}

// Parse extracts the facts from the JSON form of a plan. A change with a list of actions
// that Classify does not know is an error.
func Parse(raw []byte) (Facts, error) {
	var plan planJSON
	if err := json.Unmarshal(raw, &plan); err != nil {
		return Facts{}, fmt.Errorf("decode plan JSON: %w", err)
	}
	facts := Facts{Resources: []ResourceChange{}}
	for _, rc := range plan.ResourceChanges {
		action, err := Classify(rc.Change.Actions)
		if err != nil {
			return Facts{}, fmt.Errorf("resource %s: %w", rc.Address, err)
		}
		if !action.Changes() {
			continue
		}
		facts.count(action)
		change := ResourceChange{Address: rc.Address, Type: rc.Type, Name: rc.Name,
			Action: action, Details: []string{}}
		registerSensitive(rc.Change.Before, rc.Change.BeforeSensitive)
		registerSensitive(rc.Change.After, rc.Change.AfterSensitive)
		if action == Update || action == Replace {
			sensitive := sensitivePaths(rc.Change.BeforeSensitive, rc.Change.AfterSensitive)
			change.Details = diffAttributes(rc.Change.Before, rc.Change.After, sensitive)
		}
		facts.Resources = append(facts.Resources, change)
	}
	outputs, err := changedOutputs(plan)
	if err != nil {
		return Facts{}, err
	}
	facts.Outputs = outputs
	return facts, nil
}

// changedOutputs returns the sorted names of the outputs that the plan creates, updates or
// removes.
func changedOutputs(plan planJSON) ([]string, error) {
	outputs := []string{}
	for name, oc := range plan.OutputChanges {
		action, err := Classify(oc.Actions)
		if err != nil {
			return nil, fmt.Errorf("output %s: %w", name, err)
		}
		if action.Changes() {
			outputs = append(outputs, name)
		}
	}
	sort.Strings(outputs)
	return outputs, nil
}

// OutputChange returns the value of a string output before and after the plan. Both are
// empty when the plan does not update the output, or when a value is not a string. A list
// of actions of the output that Classify does not know is an error.
func OutputChange(raw []byte, name string) (before, after string, err error) {
	var plan struct {
		OutputChanges map[string]struct {
			Actions []string `json:"actions"`
			Before  any      `json:"before"`
			After   any      `json:"after"`
		} `json:"output_changes"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return "", "", fmt.Errorf("decode plan JSON: %w", err)
	}
	change, found := plan.OutputChanges[name]
	if !found {
		return "", "", nil
	}
	action, err := Classify(change.Actions)
	if err != nil {
		return "", "", fmt.Errorf("output %s: %w", name, err)
	}
	before, beforeOK := change.Before.(string)
	after, afterOK := change.After.(string)
	if action != Update || !beforeOK || !afterOK {
		return "", "", nil
	}
	return before, after, nil
}

// flatten turns a nested value into leaf paths. List indexes are left out of the path, so
// "spec[0].template[0]" reads as "spec.template". A multi-line string, as in the values of a
// Helm release, becomes one leaf for each YAML line.
func flatten(prefix string, v any, into map[string]string) {
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			flatten(strings.TrimPrefix(prefix+"."+k, "."), child, into)
		}
	case []any:
		for i, child := range val {
			childPrefix := prefix
			if i > 0 {
				childPrefix = fmt.Sprintf("%s[%d]", prefix, i)
			}
			flatten(childPrefix, child, into)
		}
	case string:
		if !strings.Contains(val, "\n") {
			into[prefix] = val
			return
		}
		for path, value := range yamlLeaves(val) {
			into[prefix+"."+path] = value
		}
	case nil:
	default:
		raw, _ := json.Marshal(val)
		into[prefix] = string(raw)
	}
}

// yamlLeaves reads the simple block YAML that yamlencode writes and returns leaf paths.
func yamlLeaves(text string) map[string]string {
	leaves := map[string]string{}
	parents := []string{}
	indents := []int{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.ReplaceAll(line, `"`, "")
		trimmed := strings.TrimLeft(line, " ")
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(trimmed)
		for len(indents) > 0 && indents[len(indents)-1] >= indent {
			indents = indents[:len(indents)-1]
			parents = parents[:len(parents)-1]
		}
		key, value, hasColon := strings.Cut(trimmed, ":")
		if !hasColon {
			continue
		}
		if strings.TrimSpace(value) == "" {
			parents = append(parents, key)
			indents = append(indents, indent)
			continue
		}
		leaves[strings.Join(append(append([]string{}, parents...), key), ".")] =
			strings.TrimSpace(value)
	}
	return leaves
}

// registerSensitive gives the scrubber each string that the plan marks sensitive. The
// details of a plan never show such a value, but the same value can be in a log line or
// in a file that a role reads later. The mark has the structure of the value, with true
// in the place of a sensitive part.
func registerSensitive(value, mark any) {
	switch m := mark.(type) {
	case bool:
		if m {
			registerStrings(value)
		}
	case map[string]any:
		fields, _ := value.(map[string]any)
		for name, child := range m {
			registerSensitive(fields[name], child)
		}
	case []any:
		items, _ := value.([]any)
		for i := range min(len(m), len(items)) {
			registerSensitive(items[i], m[i])
		}
	}
}

// registerStrings registers every string below a value. A block with a name and a value,
// such as an entry of set_sensitive of a Helm release, has one mark for both. Its name is
// the name of a setting and is in the chart and in the code, so only its value is a secret.
func registerStrings(value any) {
	switch v := value.(type) {
	case string:
		scrub.Add(v)
	case map[string]any:
		if _, named := v["name"].(string); named {
			v = map[string]any{"value": v["value"]}
		}
		for _, child := range v {
			registerStrings(child)
		}
	case []any:
		for _, child := range v {
			registerStrings(child)
		}
	}
}

func sensitivePaths(values ...any) map[string]bool {
	paths := map[string]bool{}
	for _, v := range values {
		flat := map[string]string{}
		flatten("", v, flat)
		for path, flag := range flat {
			if flag == "true" {
				paths[path] = true
			}
		}
	}
	return paths
}

func isSensitive(path string, sensitive map[string]bool) bool {
	for prefix := range sensitive {
		if path == prefix || strings.HasPrefix(path, prefix+".") {
			return true
		}
	}
	return false
}

const maxDetails = 12

func diffAttributes(before, after map[string]any, sensitive map[string]bool) []string {
	flatBefore, flatAfter := map[string]string{}, map[string]string{}
	flatten("", map[string]any(before), flatBefore)
	flatten("", map[string]any(after), flatAfter)
	paths := map[string]bool{}
	for p := range flatBefore {
		paths[p] = true
	}
	for p := range flatAfter {
		paths[p] = true
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	details := []string{}
	for _, p := range sorted {
		b, hasBefore := flatBefore[p]
		a, hasAfter := flatAfter[p]
		if b == a || strings.HasPrefix(p, "metadata.") || p == "id" {
			continue
		}
		if len(details) == maxDetails {
			details = append(details, "more attributes change; see the raw plan")
			break
		}
		switch {
		case isSensitive(p, sensitive):
			details = append(details, p+": (sensitive value changes)")
		case !hasBefore:
			details = append(details, fmt.Sprintf("%s: (not set) → %s", p, short(a)))
		case !hasAfter:
			details = append(details, fmt.Sprintf("%s: %s → (known after apply)", p, short(b)))
		default:
			details = append(details, fmt.Sprintf("%s: %s → %s", p, short(b), short(a)))
		}
	}
	return details
}

func short(text string) string {
	if len(text) > 80 {
		return text[:77] + "..."
	}
	return text
}
