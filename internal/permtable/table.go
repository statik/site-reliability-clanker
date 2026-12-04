// Package permtable reads the table of the AWS calls that the layers of an environment
// need, platform/stacks/aws/permissions.yaml, and asks the IAM simulator whether the agent
// roles may make them. The core and the tool scripts/verify/permaudit share it.
package permtable

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Path is the place of the table in the platform repository.
const Path = "platform/stacks/aws/permissions.yaml"

// Table is the list of AWS actions that the layers of an environment need:
// platform/stacks/aws/permissions.yaml. Its header explains each field.
type Table struct {
	// Anchors holds the YAML anchors that the entries refer to.
	Anchors yaml.Node `yaml:"x-anchors"`
	Entries []Entry   `yaml:"entries"`
}

// Entry is a group of actions on one resource with one request context.
type Entry struct {
	Layer    string              `yaml:"layer"`
	Roles    []string            `yaml:"roles"`
	Resource string              `yaml:"resource"`
	Phases   []string            `yaml:"phases"`
	Actions  []string            `yaml:"actions"`
	ARN      string              `yaml:"arn"`
	Simulate *Simulation         `yaml:"simulate"`
	Context  map[string][]string `yaml:"context"`
	Absent   []string            `yaml:"absent"`
	Expect   string              `yaml:"expect"`
	Gap      string              `yaml:"gap"`
	Form     string              `yaml:"form"`
	Source   []string            `yaml:"source"`
	Note     string              `yaml:"note"`
}

// Simulation is the form of a call that the IAM simulator gets when AWS authorizes the
// call on another resource than the Service Authorization Reference gives. The simulator
// takes only the resource of the reference (ARN). Without names the policies that the
// simulation leaves out: they decide the call on the resource that AWS tests, and the
// offline check evaluates them there.
type Simulation struct {
	ARN     string   `yaml:"arn"`
	Without []string `yaml:"without"`
}

// defaultTagPrefix starts the request tag of each tag that the provider default_tags of a
// layer adds. The required tags of the organization are default tags too.
const defaultTagPrefix = "aws:requesttag/clanker_"

// CarriesDefaultTags tells whether the call carries the default tags of the provider: the
// create or tag call of a tagged resource. Such a call carries the required tags as well.
func (e Entry) CarriesDefaultTags() bool {
	for key := range e.Context {
		if strings.HasPrefix(strings.ToLower(key), defaultTagPrefix) {
			return true
		}
	}
	return false
}

// Layers are the layers that the agent roles plan and apply.
var Layers = []string{"10-network", "20-cluster", "30-data", "40-platform", "50-app"}

// TableRoles are the roles that an entry can name. applier stands for the applier role of
// the layer of the entry. debugger and runbook act on the hosts that a layer makes; their
// entries name that layer.
var TableRoles = []string{"planner", "applier", "debugger", "runbook"}

// RolesOfLayer returns the roles of the entries of a layer in the order of a report.
func RolesOfLayer(layer string) []string {
	return []string{"planner", "applier-" + layer, "debugger", "runbook"}
}

var (
	phases       = []string{"state", "data", "create", "read", "update", "delete"}
	actionName   = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9*]+$`)
	placeholders = regexp.MustCompile(`\{[a-z_]+\}`)
)

// FormGuessed marks an entry whose arn is only the form that the Service Authorization
// Reference gives, or a form that a document suggests, and no live call showed it. EKS
// authorizes some calls on path ARNs that the reference does not give (#300), and the
// scope policy refuses every EKS call on an ARN that it does not list. The rehearsal says
// that such a call was not rehearsed in full.
const FormGuessed = "guessed"

// ExpectResourcePolicy marks an entry that a resource policy grants, for example the key
// policy of an AWS managed KMS key. Such a call needs no Allow in the identity policies,
// but no Deny may refuse it and the boundary must allow it.
const ExpectResourcePolicy = "resource-policy"

// LoadTable reads and checks the table in a file. An unknown field is an error.
func LoadTable(path string) (Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Table{}, fmt.Errorf("read the table: %w", err)
	}
	return Parse(data, path)
}

// Parse reads and checks the text of a table. name says where the text comes from, for the
// errors. An unknown field is an error.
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
	c.require(slices.Contains([]string{"", FormGuessed}, e.Form),
		"form must be empty or %q", FormGuessed)
	e.validateLists(&c)
	return errors.Join(c.problems...)
}

func (e Entry) validateLists(c *checks) {
	for _, phase := range e.Phases {
		c.require(slices.Contains(phases, phase), "phase %q is not one of %s", phase,
			strings.Join(phases, ", "))
	}
	for _, role := range e.Roles {
		c.require(slices.Contains(TableRoles, role), "role %q is not one of %s", role,
			strings.Join(TableRoles, ", "))
	}
	for _, action := range e.Actions {
		c.require(actionName.MatchString(action), "action %q is not service:Name", action)
	}
	for key, values := range e.Context {
		c.require(len(values) > 0, "context key %s needs values", key)
		c.require(!slices.Contains(e.Absent, key), "context key %s cannot be absent too", key)
	}
	c.require(!e.CarriesDefaultTags() || len(e.Context["aws:TagKeys"]) > 0,
		"a call with the default tags needs aws:TagKeys, which the required tags join")
	if e.Simulate != nil {
		c.require(e.Simulate.ARN != "", "simulate needs arn")
		c.require(e.Simulate.ARN != e.ARN, "simulate.arn must differ from arn")
	}
}

// Vars are the values of the placeholders of the table. ZoneID and AppDomain are those of the
// record of the applications of the packs (40-platform); an installation without the record
// has none.
type Vars struct {
	Partition string
	Account   string
	Region    string
	Env       string
	ZoneID    string
	AppDomain string
}

// errNoRecord means that an entry names the zone or the domain of the record of the
// applications, and the installation has no record: the entry is left out.
var errNoRecord = errors.New("the installation has no record of the applications")

// examplePack is the pack that {pack} stands for when a tool checks the whole table: the
// example host pack. A rehearsal gives each entry the pack of its host step (hostRunEntries).
const examplePack = "connect-vm"

// expand replaces the placeholders {partition}, {account}, {region}, {env}, {zone_id},
// {app_domain} and {pack}. Any other placeholder is an error.
func (v Vars) expand(text string) (string, error) {
	if (v.ZoneID == "" && strings.Contains(text, "{zone_id}")) ||
		(v.AppDomain == "" && strings.Contains(text, "{app_domain}")) {
		return "", errNoRecord
	}
	expanded := strings.NewReplacer("{partition}", v.Partition, "{account}", v.Account,
		"{region}", v.Region, "{env}", v.Env, "{zone_id}", v.ZoneID,
		"{app_domain}", v.AppDomain, packPlaceholder, examplePack).Replace(text)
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
	// Simulated is the form of the call that the IAM simulator gets, from simulate of the
	// entry. Nil: the call itself.
	Simulated *SimulatedCall
}

// SimulatedCall is a Simulation with its placeholders resolved: the resource and the ARNs
// of the policies that the simulation leaves out.
type SimulatedCall struct {
	Resource string
	Without  []string
}

// Requests resolves the entries for the given values. requiredTags are the tags that the
// organization requires, which the provider of each layer adds to its default tags: they
// join the context of each entry that carries the default tags, and a clanker_* tag wins
// over a required tag with the same key. Each request without aws:ViaAWSService gets the
// value false, as each direct call has. An entry of the record of the applications is left
// out when vars have no zone or no domain.
func (t Table) Requests(vars Vars, requiredTags map[string]string) ([]Request, error) {
	var requests []Request
	for i, entry := range t.Entries {
		call, err := entry.resolve(vars, requiredTags)
		if errors.Is(err, errNoRecord) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("entry %d (%s): %w", i+1, entry.Title(), err)
		}
		for _, role := range entry.Roles {
			if role == "applier" {
				role = "applier-" + entry.Layer
			}
			for _, action := range entry.Actions {
				request := call
				request.Entry, request.Role, request.Action = i, role, action
				requests = append(requests, request)
			}
		}
	}
	return requests, nil
}

// resolve returns the request of the entry with its placeholders resolved, without its
// entry, role and action.
func (e Entry) resolve(vars Vars, requiredTags map[string]string) (Request, error) {
	resource, err := vars.expand(e.ARN)
	if err != nil {
		return Request{}, err
	}
	context, err := e.resolveContext(vars, requiredTags)
	if err != nil {
		return Request{}, err
	}
	simulated, err := e.resolveSimulation(vars)
	if err != nil {
		return Request{}, err
	}
	return Request{Resource: resource, Context: context, Absent: e.Absent,
		Simulated: simulated}, nil
}

func (e Entry) resolveSimulation(vars Vars) (*SimulatedCall, error) {
	if e.Simulate == nil {
		return nil, nil
	}
	resource, err := vars.expand(e.Simulate.ARN)
	if err != nil {
		return nil, err
	}
	simulated := &SimulatedCall{Resource: resource}
	for _, policy := range e.Simulate.Without {
		expanded, err := vars.expand(policy)
		if err != nil {
			return nil, err
		}
		simulated.Without = append(simulated.Without, expanded)
	}
	return simulated, nil
}

func (e Entry) resolveContext(vars Vars, requiredTags map[string]string) (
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
	if e.CarriesDefaultTags() {
		addRequiredTags(context, requiredTags)
	}
	if _, set := context["aws:ViaAWSService"]; !set && !slices.Contains(e.Absent,
		"aws:ViaAWSService") {
		context["aws:ViaAWSService"] = []string{"false"}
	}
	return context, nil
}

// addRequiredTags adds each required tag to the request tags and to aws:TagKeys, unless the
// context already has a request tag with its key.
func addRequiredTags(context map[string][]string, requiredTags map[string]string) {
	for _, key := range slices.Sorted(maps.Keys(requiredTags)) {
		if _, set := context["aws:RequestTag/"+key]; set {
			continue
		}
		context["aws:RequestTag/"+key] = []string{requiredTags[key]}
		if !slices.Contains(context["aws:TagKeys"], key) {
			context["aws:TagKeys"] = append(context["aws:TagKeys"], key)
		}
	}
}

// ViaService tells whether an AWS service makes the call for the role.
func (r Request) ViaService() bool {
	values := r.Context["aws:ViaAWSService"]
	return len(values) == 1 && values[0] == "true"
}
