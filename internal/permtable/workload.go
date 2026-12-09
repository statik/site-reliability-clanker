package permtable

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// WorkloadPath is the place of the table of the calls that AWS and the controllers in the
// cluster make with the roles of 20-cluster. It is apart from the table of the agent roles,
// which the core reads at the commit of each plan and refuses with an unknown field.
const WorkloadPath = "platform/stacks/aws/workload-permissions.yaml"

// WorkloadRoles are the roles that 20-cluster makes below /clanker-workload/<env>/, by the
// end of their name clanker-<env>-<role>.
var WorkloadRoles = []string{"cluster", "node", "efs-csi"}

// WorkloadTable is the list of the calls of the roles of 20-cluster:
// platform/stacks/aws/workload-permissions.yaml. Its header explains each field.
type WorkloadTable struct {
	Entries []WorkloadEntry `yaml:"entries"`
}

// WorkloadEntry is a group of actions that one caller makes with one role of 20-cluster, on
// one resource with one request context. The fields that it shares with Entry mean the same.
type WorkloadEntry struct {
	Role    string              `yaml:"role"`
	Caller  string              `yaml:"caller"`
	Actions []string            `yaml:"actions"`
	ARN     string              `yaml:"arn"`
	Context map[string][]string `yaml:"context"`
	Absent  []string            `yaml:"absent"`
	Form    string              `yaml:"form"`
	Source  []string            `yaml:"source"`
	Note    string              `yaml:"note"`
}

// Title names the entry in a report.
func (e WorkloadEntry) Title() string {
	return fmt.Sprintf("%s role, %s", e.Role, e.Caller)
}

// LoadWorkloadTable reads and checks the table of the roles of 20-cluster in a file. An
// unknown field is an error.
func LoadWorkloadTable(path string) (WorkloadTable, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return WorkloadTable{}, fmt.Errorf("read the table of the roles of 20-cluster: %w", err)
	}
	return ParseWorkload(data, path)
}

// ParseWorkload reads and checks the text of a table of the roles of 20-cluster. name says
// where the text comes from, for the errors.
func ParseWorkload(data []byte, name string) (WorkloadTable, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var table WorkloadTable
	if err := decoder.Decode(&table); err != nil {
		return WorkloadTable{}, fmt.Errorf("read the table %s: %w", name, err)
	}
	if len(table.Entries) == 0 {
		return WorkloadTable{}, fmt.Errorf("the table %s has no entries", name)
	}
	var problems []error
	for i, entry := range table.Entries {
		if err := entry.validate(); err != nil {
			problems = append(problems, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err))
		}
	}
	return table, errors.Join(problems...)
}

func (e WorkloadEntry) validate() error {
	var c checks
	c.require(slices.Contains(WorkloadRoles, e.Role), "role %q is not one of %s", e.Role,
		strings.Join(WorkloadRoles, ", "))
	c.require(e.Caller != "", "caller is required")
	c.require(e.ARN != "", "arn is required")
	c.require(len(e.Source) > 0, "source is required")
	c.require(len(e.Actions) > 0, "actions are required")
	c.require(slices.Contains([]string{"", FormGuessed}, e.Form),
		"form must be empty or %q", FormGuessed)
	for _, action := range e.Actions {
		c.require(actionName.MatchString(action), "action %q is not service:Name", action)
	}
	for key, values := range e.Context {
		c.require(len(values) > 0, "context key %s needs values", key)
		c.require(!slices.Contains(e.Absent, key), "context key %s cannot be absent too", key)
	}
	return errors.Join(c.problems...)
}

// Requests resolves the entries for the given values: one request for each action of each
// entry, with the role of the entry. A request without aws:ViaAWSService gets the value
// false, as each direct call has.
func (t WorkloadTable) Requests(vars Vars) ([]Request, error) {
	var requests []Request
	for i, entry := range t.Entries {
		call, err := entry.resolve(vars)
		if err != nil {
			return nil, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err)
		}
		for _, action := range entry.Actions {
			request := call
			request.Entry, request.Role, request.Action = i, entry.Role, action
			requests = append(requests, request)
		}
	}
	return requests, nil
}

func (e WorkloadEntry) resolve(vars Vars) (Request, error) {
	resource, err := vars.expand(e.ARN)
	if err != nil {
		return Request{}, err
	}
	context := map[string][]string{}
	for key, values := range e.Context {
		for _, value := range values {
			expanded, err := vars.expand(value)
			if err != nil {
				return Request{}, err
			}
			context[key] = append(context[key], expanded)
		}
	}
	if _, set := context["aws:ViaAWSService"]; !set && !slices.Contains(e.Absent,
		"aws:ViaAWSService") {
		context["aws:ViaAWSService"] = []string{"false"}
	}
	return Request{Resource: resource, Context: context, Absent: e.Absent}, nil
}
