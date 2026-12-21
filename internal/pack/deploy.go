package pack

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Deploy kinds.
const (
	// DeployHelm installs a chart with Helm.
	DeployHelm = "helm"
	// DeployHost makes a machine and installs packages on it (host.go).
	DeployHost = "host"
)

// The Helm timeout of an apply, in seconds. The apply grant of a change lasts 30 minutes,
// so a timeout must end well inside it.
const (
	DefaultHelmTimeout = 300
	minHelmTimeout     = 60
	maxHelmTimeout     = 1200
)

// Limits of the lists of the deployment.
const (
	maxSettings     = 16
	maxSecrets      = 8
	maxInputs       = 4
	maxRoutePaths   = 8
	maxRouteTimeout = 3600
	maxSettingValue = 1_000_000
)

// Kinds of an input.
const (
	// InputText is one line that a person pastes, such as a licence key.
	InputText = "text"
	// InputFile is a text file that a person uploads, such as a licence file.
	InputFile = "file"
	// InputGenerated is a password that the core makes for the pack, such as the password
	// of a first administrator. Nobody gives it, and a person reads it with clanker
	// password or in the dashboard.
	InputGenerated = "generated"
)

// InputSettingPrefix starts the name of the setting of the core that holds the value of an
// input: CLANKER_PACK_<NAME>_<KEY>.
const InputSettingPrefix = "CLANKER_PACK_"

// Types of a setting.
const (
	SettingNumber = "number"
	SettingBool   = "bool"
)

// Clouds are the targets that a pack can give a values file for.
var Clouds = []string{"local", "aws", "gcp", "azure"}

// coreVariables are the variables of the application layer that the core owns on some
// target. The version variable and a setting of a pack cannot have one of these names.
var coreVariables = []string{"env_name", "state_location", "region", "location", "project_id",
	"subscription_id", "admin_token", "kubelogin_login"}

// tofuReservedVariables are the names that OpenTofu does not allow for a variable.
var tofuReservedVariables = []string{"source", "version", "providers", "count", "for_each",
	"lifecycle", "depends_on", "locals"}

// coreOutputs are the outputs of the application layer that the core owns. The URL output
// and the version output (the version variable) of a pack cannot have one of these names.
var coreOutputs = []string{"release_revision"}

// CoreVariables returns the variables of the application layer that the core owns on some
// target.
func CoreVariables() []string { return slices.Clone(coreVariables) }

// checkLayerNames checks the names that the pack gives the variables and outputs of the
// application layer: the version variable, which is also the version output, and the URL
// output. The settings are checked with checkSettings.
func (p Pack) checkLayerNames() error {
	version := p.VersionVariable
	if slices.Contains(coreVariables, version) || slices.Contains(tofuReservedVariables,
		version) || slices.Contains(coreOutputs, version) {
		return fmt.Errorf("version_variable %q is a variable or an output of the core, or a "+
			"name that OpenTofu reserves", version)
	}
	if p.URLOutput == version || slices.Contains(coreOutputs, p.URLOutput) {
		return fmt.Errorf("url_output %q is the version output (version_variable) or an "+
			"output of the core", p.URLOutput)
	}
	return nil
}

// platformHelmRoot is the root of the Helm values that the platform gives a chart. A
// setting cannot set one.
const platformHelmRoot = "platform"

var (
	// A Helm value path is dotted names only: no index, no escape, no list.
	helmPathPattern = regexp.MustCompile(
		`^[A-Za-z][A-Za-z0-9_-]{0,62}(\.[A-Za-z][A-Za-z0-9_-]{0,62}){0,7}$`)
	valuesFilePattern = regexp.MustCompile(`^values(-[a-z]+)?\.yaml$`)
)

// Deploy says how the layer of the application deploys it. Every file that it names goes
// to the directory PlatformDir of the platform repository (see PlatformFiles).
type Deploy struct {
	// Kind is DeployHelm, the layer installs a chart with Helm, or DeployHost, the layers
	// make a machine and install packages on it.
	Kind string `json:"kind"`
	// Host is the machine and the software of DeployHost.
	Host *Host `json:"host,omitempty"`
	// Chart is the directory of the main chart, inside the pack. It is optional when every
	// release has a record that names a chart.
	Chart string `json:"chart,omitempty"`
	// Values is the directory of the values files, inside the pack: values.yaml, and
	// values-<cloud>.yaml for a cloud of Clouds.
	Values string `json:"values,omitempty"`
	// Extras is the directory of a second chart, inside the pack, which the layer installs
	// after the main chart: for objects that a chart of another project does not have.
	Extras string `json:"extras,omitempty"`
	// Build is the program of the pack that builds the images of every release and
	// pushes them to a registry. The local target runs it with the registry as argument.
	// A pack whose images are in a registry already has none.
	Build string `json:"build,omitempty"`
	// Settings are the variables of the layer that a change can set, each within bounds.
	Settings []Setting `json:"settings,omitempty"`
	// Secrets are the keys of a secret that the layer makes, with a random value each.
	Secrets []string `json:"secrets,omitempty"`
	// Inputs are the values that a person gives when the pack is installed, such as a
	// licence. The platform puts them into the Secret <name>-inputs.
	Inputs []Input `json:"inputs,omitempty"`
	// OptionalGroups are groups of inputs that can have no value at all: the person
	// chooses the option of the title instead, such as an evaluation without a licence.
	OptionalGroups []OptionalGroup `json:"optional_groups,omitempty"`
	// Route is the route of the application on the gateway of the platform.
	Route *Route `json:"route"`
	// TimeoutSeconds is the Helm timeout of an apply. HelmTimeout gives the default.
	TimeoutSeconds *int `json:"timeout_seconds,omitempty"`
	// WorkloadsNamespace asks the platform for a second namespace, for the pods that the
	// application starts.
	WorkloadsNamespace bool `json:"workloads_namespace,omitempty"`
}

// Setting is one variable of the layer that sets one Helm value.
type Setting struct {
	// Variable is the name of the variable of the layer.
	Variable string `json:"variable"`
	// Type is SettingNumber, a whole number from Min to Max, or SettingBool.
	Type string `json:"type"`
	Min  *int64 `json:"min,omitempty"`
	Max  *int64 `json:"max,omitempty"`
	// Default is the value of a new environment, as a JSON number or boolean.
	Default json.RawMessage `json:"default"`
	// Value is the dotted path of the Helm value that the variable sets.
	Value string `json:"value"`
}

// Input is a value that a person gives when the pack is installed, or that the core makes
// (InputGenerated). The core keeps it as a secret of the environment, never in the
// repository, a plan or the state, and the layer of the platform writes it into the Secret
// <name>-inputs under Key.
type Input struct {
	// Key is the key of the value in the Secret <name>-inputs.
	Key string `json:"key"`
	// Title is the name that a form shows. One to three words.
	Title string `json:"title"`
	// Kind is InputText, InputFile or InputGenerated.
	Kind string `json:"kind"`
	// Group joins inputs that are alternatives: a value for one input of the group is
	// enough. An input with no group needs its own value. A generated input has no group.
	Group string `json:"group,omitempty"`
	// SignIn says how the core checks that a generated value signs in to the application
	// before the dashboard shows it. Without it the core shows the value unchecked.
	SignIn *SignIn `json:"sign_in,omitempty"`
}

// OptionalGroup is a group of inputs that can have no value. Title names the choice
// without a value in a form, such as "Evaluate".
type OptionalGroup struct {
	Group string `json:"group"`
	Title string `json:"title"`
}

// Setting returns the name of the setting of the core that holds the value of the input
// for the pack name: CLANKER_PACK_<NAME>_<KEY> in capitals, with _ for each -. The value
// of a file is in base64.
func (i Input) Setting(name string) string {
	upper := strings.ToUpper(strings.ReplaceAll(name+"_"+i.Key, "-", "_"))
	return InputSettingPrefix + upper
}

// InputNeeds returns the inputs that need a value from a person, as lists of alternatives:
// one list for each group, in the order of its first input, and one list for each input
// with no group. A value for one input of each list is enough. An optional group needs no
// value. A generated input is not a need: the core makes its value.
func (d Deploy) InputNeeds() [][]Input {
	needs := [][]Input{}
	groups := map[string]int{}
	for _, input := range d.Inputs {
		if input.Kind == InputGenerated || d.optionalGroup(input.Group) {
			continue
		}
		if index, grouped := groups[input.Group]; grouped {
			needs[index] = append(needs[index], input)
			continue
		}
		if input.Group != "" {
			groups[input.Group] = len(needs)
		}
		needs = append(needs, []Input{input})
	}
	return needs
}

// optionalGroup reports whether the group is one of deploy.optional_groups.
func (d Deploy) optionalGroup(group string) bool {
	for _, optional := range d.OptionalGroups {
		if group != "" && optional.Group == group {
			return true
		}
	}
	return false
}

// Route is the route of the application on the gateway of the platform.
type Route struct {
	// Service and Port are the Kubernetes service of the application that gets the
	// requests.
	Service string `json:"service"`
	Port    int    `json:"port"`
	// Paths are the path prefixes of the route. With none, the route has every path.
	Paths []string `json:"paths,omitempty"`
	// TimeoutSeconds is the request timeout of the route. 0 is no timeout. With none, the
	// gateway has its own default.
	TimeoutSeconds *int `json:"timeout_seconds,omitempty"`
	// Hostname gives the application a host name of its own on the domain of the
	// platform. Wildcard adds every name below it.
	Hostname bool `json:"hostname,omitempty"`
	Wildcard bool `json:"wildcard,omitempty"`
}

// WorkloadsSuffix ends the name of the namespace that deploy.workloads_namespace asks for:
// <name>-workloads.
const WorkloadsSuffix = "-workloads"

// HelmTimeout returns the Helm timeout of an apply, in seconds.
func (d Deploy) HelmTimeout() int {
	if d.TimeoutSeconds == nil {
		return DefaultHelmTimeout
	}
	return *d.TimeoutSeconds
}

// checkDeploy checks the values of the deployment. It reads no file.
func (p Pack) checkDeploy() error {
	deploy := p.Deploy
	if deploy.Kind == DeployHost {
		return p.checkHostDeploy()
	}
	if deploy.Kind != DeployHelm {
		return fmt.Errorf("deploy.kind is %q; this version reads %q or %q", deploy.Kind,
			DeployHelm, DeployHost)
	}
	if deploy.Host != nil {
		return fmt.Errorf("deploy.host is only for deploy.kind %q", DeployHost)
	}
	if outOfRange(deploy.TimeoutSeconds, minHelmTimeout, maxHelmTimeout) {
		return fmt.Errorf("deploy.timeout_seconds is %d; it must be from %d to %d",
			*deploy.TimeoutSeconds, minHelmTimeout, maxHelmTimeout)
	}
	if err := checkSecrets(deploy.Secrets); err != nil {
		return err
	}
	if err := checkInputs(deploy.Inputs, deploy.OptionalGroups); err != nil {
		return err
	}
	// The targets of the platform name the namespace, and a target must be a name.
	if workloads := p.Name + WorkloadsSuffix; deploy.WorkloadsNamespace &&
		!namePattern.MatchString(workloads) {
		return fmt.Errorf("deploy.workloads_namespace asks for the namespace %s, which does "+
			"not match %s; give the pack a name of at most %d characters", workloads,
			namePattern, maxNameLength-len(WorkloadsSuffix))
	}
	if err := checkRoute(deploy.Route); err != nil {
		return err
	}
	return p.checkSettings()
}

func checkSecrets(secrets []string) error {
	if badLength(secrets, maxSecrets) {
		return fmt.Errorf("deploy.secrets must have 1 to %d keys", maxSecrets)
	}
	for index, key := range secrets {
		if !namePattern.MatchString(key) || slices.Contains(secrets[:index], key) {
			return fmt.Errorf("the key %q of deploy.secrets must match %s and be in the list "+
				"one time", key, namePattern)
		}
	}
	return nil
}

func checkInputs(inputs []Input, optional []OptionalGroup) error {
	if badLength(inputs, maxInputs) {
		return fmt.Errorf("deploy.inputs must have 1 to %d inputs", maxInputs)
	}
	keys, groups := []string{}, []string{}
	for _, input := range inputs {
		if err := checkInput(input, keys); err != nil {
			return err
		}
		keys, groups = append(keys, input.Key), append(groups, input.Group)
	}
	return checkOptionalGroups(optional, groups)
}

// checkOptionalGroups checks that each optional group is a group of the inputs, one time,
// with a title of one to three words.
func checkOptionalGroups(optional []OptionalGroup, groups []string) error {
	seen := []string{}
	for _, group := range optional {
		if group.Group == "" || !slices.Contains(groups, group.Group) ||
			slices.Contains(seen, group.Group) {
			return fmt.Errorf("deploy.optional_groups names %q, which must be a group of "+
				"deploy.inputs, one time", group.Group)
		}
		if !titlePattern.MatchString(group.Title) {
			return fmt.Errorf("the title %q of the optional group %s must be one to three "+
				"words that match %s", group.Title, group.Group, titlePattern)
		}
		seen = append(seen, group.Group)
	}
	return nil
}

// checkInput checks one input against the keys of the inputs before it.
func checkInput(input Input, keys []string) error {
	if !namePattern.MatchString(input.Key) || slices.Contains(keys, input.Key) {
		return fmt.Errorf("the key %q of deploy.inputs must match %s and be in the list one "+
			"time", input.Key, namePattern)
	}
	if !titlePattern.MatchString(input.Title) {
		return fmt.Errorf("the title %q of the input %s must be one to three words that "+
			"match %s", input.Title, input.Key, titlePattern)
	}
	if err := checkInputKind(input); err != nil {
		return err
	}
	if input.Group != "" && !namePattern.MatchString(input.Group) {
		return fmt.Errorf("the group %q of the input %s must match %s", input.Group,
			input.Key, namePattern)
	}
	return nil
}

// checkInputKind checks the kind of an input. A generated input has no group: the core
// makes its value, so it is no alternative to another input.
func checkInputKind(input Input) error {
	if !slices.Contains([]string{InputText, InputFile, InputGenerated}, input.Kind) {
		return fmt.Errorf("the input %s has the kind %q; this version reads %q, %q or %q",
			input.Key, input.Kind, InputText, InputFile, InputGenerated)
	}
	if input.Kind == InputGenerated && input.Group != "" {
		return fmt.Errorf("the generated input %s has the group %q: the core makes its "+
			"value, so it is no alternative to another input", input.Key, input.Group)
	}
	return nil
}

func checkRoute(route *Route) error {
	if route == nil {
		return fmt.Errorf("deploy.route is required: the checks reach the application " +
			"through it")
	}
	if !namePattern.MatchString(route.Service) {
		return fmt.Errorf("deploy.route.service is %q; it must match %s", route.Service,
			namePattern)
	}
	if route.Port < 1 || route.Port > 65535 {
		return fmt.Errorf("deploy.route.port is %d; it must be from 1 to 65535", route.Port)
	}
	if outOfRange(route.TimeoutSeconds, 0, maxRouteTimeout) {
		return fmt.Errorf("deploy.route.timeout_seconds is %d; it must be from 0 (no "+
			"timeout) to %d", *route.TimeoutSeconds, maxRouteTimeout)
	}
	if route.Wildcard && !route.Hostname {
		return fmt.Errorf("deploy.route.wildcard needs deploy.route.hostname")
	}
	return checkRoutePaths(route.Paths)
}

func checkRoutePaths(paths []string) error {
	if badLength(paths, maxRoutePaths) {
		return fmt.Errorf("deploy.route.paths must have 1 to %d prefixes; with none, the "+
			"route has every path", maxRoutePaths)
	}
	for index, prefix := range paths {
		if !urlPathPattern.MatchString(prefix) || hasDotStep(prefix) ||
			slices.Contains(paths[:index], prefix) {
			return fmt.Errorf("the prefix %q of deploy.route.paths must match %s, have no "+
				"\".\" or \"..\" step, and be in the list one time", prefix, urlPathPattern)
		}
	}
	return nil
}

// outOfRange reports whether an optional number is given and is outside low to high.
func outOfRange(value *int, low, high int) bool {
	return value != nil && (*value < low || *value > high)
}

// badLength reports whether an optional list is given and does not have 1 to most entries.
func badLength[T any](list []T, most int) bool {
	return list != nil && (len(list) == 0 || len(list) > most)
}

// hasDotStep reports whether a path with slashes has a "." or ".." step.
func hasDotStep(value string) bool {
	steps := strings.Split(value, "/")
	return slices.Contains(steps, ".") || slices.Contains(steps, "..")
}

// between reports whether value is from low to high.
func between(value, low, high int64) bool { return value >= low && value <= high }

func (p Pack) checkSettings() error {
	settings := p.Deploy.Settings
	if badLength(settings, maxSettings) {
		return fmt.Errorf("deploy.settings must have 1 to %d entries", maxSettings)
	}
	taken := slices.Concat([]string{p.VersionVariable}, coreVariables, tofuReservedVariables)
	paths := []string{}
	for _, setting := range settings {
		if err := checkSetting(setting, taken, paths); err != nil {
			return err
		}
		taken, paths = append(taken, setting.Variable), append(paths, setting.Value)
	}
	return nil
}

// checkSetting checks one setting against the variables and the Helm paths before it.
func checkSetting(setting Setting, taken, paths []string) error {
	name := setting.Variable
	if !variablePattern.MatchString(name) {
		return fmt.Errorf("the setting %q must match %s", name, variablePattern)
	}
	if slices.Contains(taken, name) {
		return fmt.Errorf("the setting %s has the name of the version variable, of a variable "+
			"of the core, of another setting, or a name that OpenTofu reserves", name)
	}
	if err := checkSettingPath(setting, paths); err != nil {
		return err
	}
	switch setting.Type {
	case SettingNumber:
		return checkNumberSetting(setting)
	case SettingBool:
		return checkBoolSetting(setting)
	}
	return fmt.Errorf("the setting %s has the type %q; this version reads %q or %q", name,
		setting.Type, SettingNumber, SettingBool)
}

// checkSettingPath refuses a Helm path that is not plain, that is a value of the platform,
// or that is inside the path of another setting, or around it.
func checkSettingPath(setting Setting, paths []string) error {
	value := setting.Value
	if !helmPathPattern.MatchString(value) || overlaps(value, platformHelmRoot) {
		return fmt.Errorf("the value %q of the setting %s must be a dotted Helm path that "+
			"matches %s, outside %q", value, setting.Variable, helmPathPattern, platformHelmRoot)
	}
	for _, other := range paths {
		if overlaps(value, other) {
			return fmt.Errorf("the value %s of the setting %s overlaps the value %s of another "+
				"setting", value, setting.Variable, other)
		}
	}
	return nil
}

// overlaps reports whether one dotted path is the other or inside it.
func overlaps(a, b string) bool {
	return strings.HasPrefix(a+".", b+".") || strings.HasPrefix(b+".", a+".")
}

func checkBoolSetting(setting Setting) error {
	if setting.Min != nil || setting.Max != nil {
		return fmt.Errorf("the setting %s is a bool and has no min or max", setting.Variable)
	}
	if raw := string(setting.Default); raw != "true" && raw != "false" {
		return fmt.Errorf("the default of the setting %s must be true or false",
			setting.Variable)
	}
	return nil
}

func checkNumberSetting(setting Setting) error {
	name := setting.Variable
	if setting.Min == nil || setting.Max == nil {
		return fmt.Errorf("the setting %s is a number and needs min and max", name)
	}
	low, high := *setting.Min, *setting.Max
	if !between(low, 0, high) || high > maxSettingValue {
		return fmt.Errorf("the setting %s has min %d and max %d; they must be from 0 to %d, "+
			"with min not above max", name, low, high, maxSettingValue)
	}
	value, err := strconv.ParseInt(string(setting.Default), 10, 64)
	if err != nil || !between(value, low, high) {
		return fmt.Errorf("the default of the setting %s must be a whole number from %d to %d",
			name, low, high)
	}
	return nil
}

// checkDeployFiles checks the directories of the deployment, which are files of the pack.
func (p Pack) checkDeployFiles() error {
	if p.IsHost() {
		return p.checkHostFilesOfThePack()
	}
	for field, dir := range map[string]string{"deploy.chart": p.Deploy.Chart,
		"deploy.extras": p.Deploy.Extras} {
		if dir == "" {
			continue
		}
		if _, err := fs.Stat(p.files, path.Join(dir, "Chart.yaml")); err != nil {
			return fmt.Errorf("%s is %q, which has no Chart.yaml", field, dir)
		}
	}
	if p.Deploy.Values == "" {
		return nil
	}
	return p.checkValuesFiles()
}

// checkValuesFiles checks that the directory of the values has values.yaml and otherwise
// only values-<cloud>.yaml. It does not parse the YAML.
func (p Pack) checkValuesFiles() error {
	files, err := p.partFiles(p.Deploy.Values)
	if err != nil {
		return fmt.Errorf("deploy.values: %w", err)
	}
	if !slices.Contains(files, "values.yaml") {
		return fmt.Errorf("deploy.values: %s has no values.yaml", p.Deploy.Values)
	}
	for _, file := range files {
		cloud := strings.TrimSuffix(strings.TrimPrefix(file, "values-"), ".yaml")
		if !valuesFilePattern.MatchString(file) || (file != "values.yaml" &&
			!slices.Contains(Clouds, cloud)) {
			return fmt.Errorf("deploy.values: %s/%s is not values.yaml or values-<cloud>.yaml "+
				"for a cloud of %s", p.Deploy.Values, file, strings.Join(Clouds, ", "))
		}
	}
	return nil
}
