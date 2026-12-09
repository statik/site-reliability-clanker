package gcppermtable

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// roleKey names a role of an identity.
type roleKey struct{ identity, role string }

// findings returns what each role of each agent identity grants beyond its entries.
func (c checker) findings(needs []Need) []RoleFinding {
	needed := map[string]map[string][]string{}
	for _, need := range needs {
		if needed[need.Identity] == nil {
			needed[need.Identity] = map[string][]string{}
		}
		needed[need.Identity][need.Permission] = append(needed[need.Identity][need.Permission],
			need.Resource)
	}
	grouped := map[roleKey][]Binding{}
	for _, binding := range c.rendered.Bindings {
		if isAgentIdentity(binding.Identity) {
			key := roleKey{binding.Identity, binding.Role}
			grouped[key] = append(grouped[key], binding)
		}
	}
	keys := slices.SortedFunc(maps.Keys(grouped), func(a, b roleKey) int {
		return strings.Compare(a.identity+" "+a.role, b.identity+" "+b.role)
	})
	findings := make([]RoleFinding, 0, len(keys))
	for _, key := range keys {
		findings = append(findings, c.finding(key, grouped[key], needed[key.identity]))
	}
	return findings
}

// finding judges one role of an identity, granted by one or more bindings.
func (c checker) finding(key roleKey, bindings []Binding,
	needed map[string][]string) RoleFinding {
	finding := RoleFinding{Identity: key.identity, Role: key.role, Listed: c.listed(key)}
	for _, binding := range bindings {
		finding.Levels = append(finding.Levels, binding.Level)
	}
	custom := !strings.HasPrefix(key.role, "roles/")
	permissions, _ := c.permissionsOf(key.role)
	for _, permission := range slices.Sorted(slices.Values(permissions)) {
		resources, isNeeded := needed[permission]
		if !isNeeded {
			finding.Surplus = append(finding.Surplus, permission)
			if custom || Sensitive(permission) {
				finding.Gated = append(finding.Gated, permission)
			}
			continue
		}
		finding.Needed++
		if !Sensitive(permission) {
			continue
		}
		if reason := c.wider(bindings, resources); reason != "" {
			finding.Gated = append(finding.Gated, permission+" ("+reason+")")
		}
	}
	return finding
}

// listed returns the overgrant of the table for a role of an identity, or nil.
func (c checker) listed(key roleKey) *Overgrant {
	for i, over := range c.table.Overgrants {
		if over.Identity == key.identity && over.Role == key.role {
			return &c.table.Overgrants[i]
		}
	}
	return nil
}

// wider says how a binding grants a permission on more resources than the entries need it
// on, or "". A binding on the project with a condition, and one on a single account or
// secret, are taken as scoped.
func (c checker) wider(bindings []Binding, resources []string) string {
	for _, binding := range bindings {
		switch binding.Level {
		case LevelProject:
			if binding.Condition == "" && !slices.Contains(resources, "") {
				return fmt.Sprintf("granted on the whole project, needed on %d named resources",
					len(slices.Compact(slices.Sorted(slices.Values(resources)))))
			}
		case LevelBucket:
			if reason := c.widerInBucket(binding, resources); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// widerInBucket says how a binding on a bucket grants objects that the entries do not name:
// every object, the objects of another environment, or those of another layer.
func (c checker) widerInBucket(binding Binding, resources []string) string {
	objects := "//storage.googleapis.com/projects/_/buckets/" + binding.Target + "/objects/"
	if !allHavePrefix(resources, objects) {
		return ""
	}
	if binding.Condition == "" {
		return "granted on every object of the bucket " + binding.Target
	}
	for _, probe := range []struct {
		depth int
		what  string
	}{
		{3, "another environment"}, {2, "another layer"}} {
		name := swapSegment(resources[0], probe.depth)
		if name != "" && !slices.Contains(resources, name) &&
			evaluate(binding.Condition, resourceName(name, c.vars.Project)) == yes {
			return "granted on the objects of " + probe.what + " too, such as " + name
		}
	}
	return ""
}

// swapSegment replaces the segment of the object name at depth from its end, 1 being the
// last, with "another", or returns "" when the object name is not that deep.
func swapSegment(name string, depth int) string {
	parts := strings.Split(name, "/")
	at := len(parts) - depth
	if objects := slices.Index(parts, "objects"); objects < 0 || at <= objects {
		return ""
	}
	parts[at] = "another"
	return strings.Join(parts, "/")
}

func allHavePrefix(values []string, prefix string) bool {
	for _, value := range values {
		if !strings.HasPrefix(value, prefix) {
			return false
		}
	}
	return len(values) > 0
}

// overgrantProblems fails each gated finding that the table does not list, and each listed
// overgrant that grants nothing gated.
func (c checker) overgrantProblems(findings []RoleFinding) []string {
	var problems []string
	gated := map[roleKey]bool{}
	for _, finding := range findings {
		if len(finding.Gated) == 0 {
			continue
		}
		gated[roleKey{finding.Identity, finding.Role}] = true
		if finding.Listed == nil {
			problems = append(problems, fmt.Sprintf("%s has %s, which grants %d sensitive "+
				"permissions more than its entries need: narrow it, or list it under "+
				"overgrants with its issue", finding.Identity, finding.Role, len(finding.Gated)))
		}
	}
	for _, over := range c.table.Overgrants {
		if !gated[roleKey{over.Identity, over.Role}] {
			problems = append(problems, fmt.Sprintf("overgrant %s %s (%s) grants nothing "+
				"sensitive more now, or the module does not bind it: remove it from %s",
				over.Identity, over.Role, over.Issue, Path))
		}
	}
	return problems
}
