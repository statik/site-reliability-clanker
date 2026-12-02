package main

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

// Table is the list of AWS actions that the layers of an environment need:
// platform/stacks/aws/permissions.yaml. Its header explains each field.
type Table struct {
	// Anchors holds the YAML anchors that the entries refer to.
	Anchors yaml.Node `yaml:"x-anchors"`
	Entries []Entry   `yaml:"entries"`
}

// Entry is a group of actions on one resource with one request context.
type Entry struct {
	Layer        string              `yaml:"layer"`
	Roles        []string            `yaml:"roles"`
	Resource     string              `yaml:"resource"`
	Phases       []string            `yaml:"phases"`
	Actions      []string            `yaml:"actions"`
	ARN          string              `yaml:"arn"`
	Context      map[string][]string `yaml:"context"`
	Absent       []string            `yaml:"absent"`
	InstanceTags bool                `yaml:"instance_tags"`
	Expect       string              `yaml:"expect"`
	Gap          string              `yaml:"gap"`
	Source       []string            `yaml:"source"`
	Note         string              `yaml:"note"`
}

// Layers are the layers that the agent roles plan and apply.
var Layers = []string{"10-network", "20-cluster", "30-data", "40-platform", "50-app"}

var (
	phases       = []string{"state", "data", "create", "read", "update", "delete"}
	actionName   = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9*]+$`)
	placeholders = regexp.MustCompile(`\{[a-z_]+\}`)
)

// ExpectResourcePolicy marks an entry that a resource policy grants, for example the key
// policy of an AWS managed KMS key. Such a call needs no Allow in the identity policies,
// but no Deny may refuse it and the boundary must allow it.
const ExpectResourcePolicy = "resource-policy"

// LoadTable reads and checks the table. An unknown field is an error.
func LoadTable(path string) (Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Table{}, fmt.Errorf("read the table: %w", err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var table Table
	if err := decoder.Decode(&table); err != nil {
		return Table{}, fmt.Errorf("read the table %s: %w", path, err)
	}
	if len(table.Entries) == 0 {
		return Table{}, fmt.Errorf("the table %s has no entries", path)
	}
	var problems []error
	for i, entry := range table.Entries {
		if err := entry.validate(); err != nil {
			problems = append(problems, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err))
		}
	}
	return table, errors.Join(problems...)
}

// Title names the entry in a report.
func (e Entry) Title() string {
	return fmt.Sprintf("%s %s %s", e.Layer, e.Resource, strings.Join(e.Phases, "/"))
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
	c.require(e.ARN != "", "arn is required")
	c.require(len(e.Source) > 0, "source is required")
	c.require(len(e.Roles) > 0, "roles are required")
	c.require(len(e.Actions) > 0, "actions are required")
	c.require(len(e.Phases) > 0, "phases are required")
	c.require(slices.Contains([]string{"", ExpectResourcePolicy}, e.Expect),
		"expect must be empty or %q", ExpectResourcePolicy)
	e.validateLists(&c)
	return errors.Join(c.problems...)
}

func (e Entry) validateLists(c *checks) {
	for _, phase := range e.Phases {
		c.require(slices.Contains(phases, phase), "phase %q is not one of %s", phase,
			strings.Join(phases, ", "))
	}
	for _, role := range e.Roles {
		c.require(slices.Contains([]string{"planner", "applier"}, role),
			"role %q is not planner or applier", role)
	}
	for _, action := range e.Actions {
		c.require(actionName.MatchString(action), "action %q is not service:Name", action)
	}
	for key, values := range e.Context {
		c.require(len(values) > 0, "context key %s needs values", key)
		c.require(!slices.Contains(e.Absent, key), "context key %s cannot be absent too", key)
	}
}

// Vars are the values of the placeholders of the table.
type Vars struct {
	Partition string
	Account   string
	Region    string
	Env       string
}

// expand replaces the placeholders {partition}, {account}, {region} and {env}. Any other
// placeholder is an error.
func (v Vars) expand(text string) (string, error) {
	expanded := strings.NewReplacer("{partition}", v.Partition, "{account}", v.Account,
		"{region}", v.Region, "{env}", v.Env).Replace(text)
	if left := placeholders.FindString(expanded); left != "" {
		return "", fmt.Errorf("unknown placeholder %s in %q", left, text)
	}
	return expanded, nil
}

// Request is one call that the table says a role makes: an action on a resource, with the
// request context that decides it.
type Request struct {
	Entry    int
	Role     string
	Action   string
	Resource string
	Context  map[string][]string
	Absent   []string
}

// Requests resolves the entries for the given values. instanceTags are the tags that the
// organization requires on each instance launch: they join the context of each entry with
// instance_tags. Each request without aws:ViaAWSService gets the value false, as each direct
// call has.
func (t Table) Requests(vars Vars, instanceTags map[string]string) ([]Request, error) {
	var requests []Request
	for i, entry := range t.Entries {
		resource, err := vars.expand(entry.ARN)
		if err != nil {
			return nil, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err)
		}
		context, err := entry.resolveContext(vars, instanceTags)
		if err != nil {
			return nil, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err)
		}
		for _, role := range entry.Roles {
			if role == "applier" {
				role = "applier-" + entry.Layer
			}
			for _, action := range entry.Actions {
				requests = append(requests, Request{Entry: i, Role: role, Action: action,
					Resource: resource, Context: context, Absent: entry.Absent})
			}
		}
	}
	return requests, nil
}

func (e Entry) resolveContext(vars Vars, instanceTags map[string]string) (
	map[string][]string, error) {
	context := map[string][]string{}
	for key, values := range e.Context {
		for _, value := range values {
			expanded, err := vars.expand(value)
			if err != nil {
				return nil, err
			}
			context[key] = append(context[key], expanded)
		}
	}
	if e.InstanceTags {
		for _, key := range sortedKeys(instanceTags) {
			context["aws:RequestTag/"+key] = []string{instanceTags[key]}
			context["aws:TagKeys"] = append(context["aws:TagKeys"], key)
		}
	}
	if _, set := context["aws:ViaAWSService"]; !set && !slices.Contains(e.Absent,
		"aws:ViaAWSService") {
		context["aws:ViaAWSService"] = []string{"false"}
	}
	return context, nil
}

// ViaService tells whether an AWS service makes the call for the role.
func (r Request) ViaService() bool {
	values := r.Context["aws:ViaAWSService"]
	return len(values) == 1 && values[0] == "true"
}
