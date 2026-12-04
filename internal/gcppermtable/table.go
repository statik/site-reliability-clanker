// Package gcppermtable reads the table of the Google Cloud IAM permissions that the layers of
// an environment and the home stack need, platform/stacks/gcp/permissions.yaml, and checks
// offline that the role bindings of platform/modules/gcp/agent-identities grant them and no
// sensitive permission more. It is the Google Cloud counterpart of internal/permtable.
package gcppermtable

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Path is the place of the table in the platform repository.
const Path = "platform/stacks/gcp/permissions.yaml"

// Table is the list of the permissions that the layers need, and the over-grants that are
// known: platform/stacks/gcp/permissions.yaml. Its header explains each field.
type Table struct {
	Entries    []Entry     `yaml:"entries"`
	Overgrants []Overgrant `yaml:"overgrants"`
}

// Entry is a group of permissions on one resource.
type Entry struct {
	Layer       string   `yaml:"layer"`
	Roles       []string `yaml:"roles"`
	Resource    string   `yaml:"resource"`
	Phases      []string `yaml:"phases"`
	Permissions []string `yaml:"permissions"`
	On          string   `yaml:"on"`
	Planned     bool     `yaml:"planned"`
	Gap         string   `yaml:"gap"`
	Source      []string `yaml:"source"`
	Note        string   `yaml:"note"`
}

// Overgrant is a binding of an agent identity that is known to grant a sensitive permission
// more than its entries need, with the issue that fixes it.
type Overgrant struct {
	Identity string `yaml:"identity"`
	Role     string `yaml:"role"`
	Issue    string `yaml:"issue"`
	Note     string `yaml:"note"`
}

// AgentLayers are the layers that the agent identities plan and apply.
var AgentLayers = []string{"10-network", "20-cluster", "30-data", "40-platform", "50-app"}

// Layers are the layers that an entry can name: 00-bootstrap, the agent layers, and home,
// the home stack of the control plane.
var Layers = append(append([]string{"00-bootstrap"}, AgentLayers...), "home")

// Roles of an entry. Applier stands for applier-<layer> of the layer of the entry.
const (
	Planner = "planner"
	Applier = "applier"
	Person  = "person"
)

var (
	phases         = []string{"state", "data", "create", "read", "update", "delete"}
	permissionName = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-zA-Z0-9]+){2,}$`)
	issueReference = regexp.MustCompile(`^#[0-9]+`)
	placeholder    = regexp.MustCompile(`\{[a-z_]+\}`)
)

// LoadTable reads and checks the table in a file. An unknown field is an error.
func LoadTable(path string) (Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Table{}, fmt.Errorf("read the table: %w", err)
	}
	return Parse(data, path)
}

// Parse reads and checks the text of a table. name says where the text comes from.
func Parse(data []byte, name string) (Table, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var table Table
	if err := decoder.Decode(&table); err != nil {
		return Table{}, fmt.Errorf("read the table %s: %w", name, err)
	}
	if len(table.Entries) == 0 {
		return Table{}, fmt.Errorf("the table %s has no entries", name)
	}
	var problems []error
	for i, entry := range table.Entries {
		if err := entry.validate(); err != nil {
			problems = append(problems, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err))
		}
	}
	problems = append(problems, table.validateOvergrants()...)
	return table, errors.Join(problems...)
}

// Title names the entry in a report.
func (e Entry) Title() string {
	return fmt.Sprintf("%s %s %s", e.Layer, e.Resource, strings.Join(e.Phases, "/"))
}

// Identities returns the identity of each role of the entry: planner, applier-<layer> or
// person.
func (e Entry) Identities() []string {
	identities := make([]string, 0, len(e.Roles))
	for _, role := range e.Roles {
		identities = append(identities, identityOf(role, e.Layer))
	}
	return identities
}

func identityOf(role, layer string) string {
	if role == Applier {
		return "applier-" + layer
	}
	return role
}

// checks collects the problems of an entry.
type checks struct {
	problems []error
}

func (c *checks) require(ok bool, format string, args ...any) {
	if !ok {
		c.problems = append(c.problems, fmt.Errorf(format, args...))
	}
}

func (e Entry) validate() error {
	var c checks
	c.require(slices.Contains(Layers, e.Layer), "layer %q is not one of %s", e.Layer,
		strings.Join(Layers, ", "))
	c.require(e.Resource != "", "resource is required")
	c.require(len(e.Source) > 0, "source is required")
	c.require(len(e.Roles) > 0, "roles are required")
	c.require(len(e.Permissions) > 0, "permissions are required")
	c.require(len(e.Phases) > 0, "phases are required")
	c.require(!e.Planned || e.Layer == "home", "only an entry of home can be planned")
	c.require(e.Gap == "" || issueReference.MatchString(e.Gap),
		"gap %q must start with its issue, such as #386", e.Gap)
	c.require(e.On == "" || strings.HasPrefix(e.On, "//"),
		"on %q must be a full resource name that starts with //", e.On)
	for _, phase := range e.Phases {
		c.require(slices.Contains(phases, phase), "phase %q is not one of %s", phase,
			strings.Join(phases, ", "))
	}
	for _, role := range e.Roles {
		c.require(roleFits(role, e.Layer), "role %q does not fit the layer %s", role, e.Layer)
	}
	for i, permission := range e.Permissions {
		c.require(permissionName.MatchString(permission),
			"permission %q is not service.resource.verb", permission)
		c.require(!slices.Contains(e.Permissions[:i], permission),
			"permission %s is listed twice", permission)
	}
	return errors.Join(c.problems...)
}

// roleFits tells whether a role can make the calls of a layer: the person installs
// 00-bootstrap and the home stack, and the agent identities plan and apply the others.
func roleFits(role, layer string) bool {
	switch role {
	case Person:
		return layer == "00-bootstrap" || layer == "home"
	case Planner, Applier:
		return slices.Contains(AgentLayers, layer)
	}
	return false
}

func (t Table) validateOvergrants() []error {
	var problems []error
	seen := map[string]bool{}
	for i, over := range t.Overgrants {
		key := over.Identity + " " + over.Role
		switch {
		case !isAgentIdentity(over.Identity):
			problems = append(problems, fmt.Errorf("overgrant %d: %q is not planner or "+
				"applier-<layer>", i+1, over.Identity))
		case over.Role == "":
			problems = append(problems, fmt.Errorf("overgrant %d: role is required", i+1))
		case !issueReference.MatchString(over.Issue):
			problems = append(problems, fmt.Errorf("overgrant %d (%s): issue %q must be "+
				"an issue such as #385", i+1, key, over.Issue))
		case seen[key]:
			problems = append(problems, fmt.Errorf("overgrant %d: %s is listed twice", i+1,
				key))
		}
		seen[key] = true
	}
	return problems
}

// AgentIdentities are the agent identities that the table names: the planner and the
// applier of each agent layer.
func AgentIdentities() []string {
	identities := []string{Planner}
	for _, layer := range AgentLayers {
		identities = append(identities, "applier-"+layer)
	}
	return identities
}

func isAgentIdentity(identity string) bool {
	return slices.Contains(AgentIdentities(), identity)
}

// Vars are the values of the placeholders of the table.
type Vars struct {
	Project     string
	Env         string
	StateBucket string
	NodeAccount string
}

// Expand replaces the placeholders {project}, {env}, {state_bucket} and {node_account}. A
// placeholder without a value, or any other placeholder, is an error.
func (v Vars) Expand(text string) (string, error) {
	values := map[string]string{"{project}": v.Project, "{env}": v.Env,
		"{state_bucket}": v.StateBucket, "{node_account}": v.NodeAccount}
	var missing []string
	expanded := placeholder.ReplaceAllStringFunc(text, func(name string) string {
		value, known := values[name]
		if !known || value == "" {
			missing = append(missing, name)
			return name
		}
		return value
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("no value for %s in %q", strings.Join(missing, ", "), text)
	}
	return expanded, nil
}

// Need is one permission that an identity needs on a resource, from an entry of the table.
type Need struct {
	Entry      int
	Identity   string
	Permission string
	// Resource is the full resource name that IAM tests, or "" for the project.
	Resource string
}

// Needs resolves the entries for the given values. Only names the identities to keep, or
// all of them when it is empty.
func (t Table) Needs(vars Vars, only ...string) ([]Need, error) {
	var needs []Need
	for i, entry := range t.Entries {
		resource := ""
		if entry.On != "" {
			var err error
			if resource, err = vars.Expand(entry.On); err != nil {
				return nil, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err)
			}
		}
		for _, identity := range entry.Identities() {
			if len(only) > 0 && !slices.Contains(only, identity) {
				continue
			}
			for _, permission := range entry.Permissions {
				needs = append(needs, Need{Entry: i, Identity: identity,
					Permission: permission, Resource: resource})
			}
		}
	}
	return needs, nil
}

// Permissions returns each permission that the table names once, sorted.
func (t Table) Permissions() []string {
	seen := map[string]bool{}
	for _, entry := range t.Entries {
		for _, permission := range entry.Permissions {
			seen[permission] = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
