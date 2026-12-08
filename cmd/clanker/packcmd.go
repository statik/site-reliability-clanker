package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/bundle"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/packstore"
)

const packUsage = `Usage:
  clanker pack validate DIR
      Check the application pack in the directory DIR. Prints one line for each check.
      The exit status is 1 when a check fails.
  clanker pack import URL --tag TAG [--dir NAME] [--data DIR]
      Clone the tag TAG of the git repository at URL (https, ssh, or a directory of this
      machine), check the pack in its directory NAME (default: the root), and copy it to
      DIR/packs/<name>/<version>. Start the control plane with that directory as --pack.
`

// runPack runs `clanker pack`. Its output is plain text with no prompt, so a program can
// use it as a person does.
func runPack(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("clanker pack needs a command\n\n%s", packUsage)
	}
	switch args[0] {
	case "validate":
		return packValidate(args[1:], out)
	case "import":
		return packImport(ctx, args[1:], out)
	case "help", "--help", "-h":
		fmt.Fprint(out, packUsage)
		return nil
	}
	return fmt.Errorf("clanker pack %s does not exist\n\n%s", args[0], packUsage)
}

func packValidate(args []string, out io.Writer) error {
	if len(args) != 1 {
		return fmt.Errorf("clanker pack validate needs one directory\n\n%s", packUsage)
	}
	app, err := packstore.LoadDir(args[0])
	if err == nil {
		// The file of a Helm pack is the same on every target; a host pack runs on AWS only.
		_, err = applayer.AppTF(applayer.HostCloud, applayer.Installed{Pack: app}, false)
	}
	if err != nil {
		fmt.Fprintf(out, "FAIL  %v\n", err)
		return errors.New("the pack is not correct")
	}
	for _, line := range packFacts(app) {
		fmt.Fprintf(out, "ok    %s\n", line)
	}
	hash, err := pack.Hash(app.Files())
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "ok    hash: sha256 %s\n", hash)
	return nil
}

// packFacts returns one line for each part of a pack that the checks passed.
func packFacts(app pack.Pack) []string {
	lines := []string{
		fmt.Sprintf("manifest: %s %s (%s), schema %d", app.Name, app.Version, app.Title, app.Schema),
		"deployment: " + deploymentFact(app),
		fmt.Sprintf("application layer: %s/%s with the variable %s, %d settings and the "+
			"outputs %s and %s", app.Layer, applayer.AppFile(app.Name), app.VersionVariable,
			len(app.Deploy.Settings), app.URLOutput, app.VersionVariable),
		"settings: " + settingsFact(app.Deploy.Settings),
		"route: " + routeFact(*app.Deploy.Route),
		"secrets: " + listOrNone(app.Deploy.Secrets),
		"inputs: " + inputsFact(app),
		fmt.Sprintf("releases: repository %s, first release %s", app.Releases.Repository,
			app.Releases.First),
		"release records: " + recordsFact(app),
		fmt.Sprintf("components: %s", strings.Join(componentFacts(app), ", ")),
		"diagnostics: " + diagnosticsFact(app),
		fmt.Sprintf("checks: %s", strings.Join(checkFacts(app), ", ")),
		"version: " + versionFact(app),
		"incident: " + incidentFact(app),
	}
	if app.IsHost() {
		lines = append(lines, "host: "+hostFact(*app.Deploy.Host),
			"optional inputs: "+optionalFact(app),
			"install: on the target "+applayer.HostCloud+" only; the step licence brings a "+
				"licence file or key that the core wrote into the parameters of the host; "+
				"the route is not built yet (docs/PACKS.md E.16)")
	}
	for _, part := range app.CheckParts() {
		lines = append(lines, part.Name+": "+part.Detail)
	}
	for name, dir := range map[string]string{"runbooks": app.Runbooks, "eval cases": app.Evals} {
		if dir == "" {
			lines = append(lines, name+": none")
		}
	}
	return lines
}

// hostFact says what machine a host pack gets and what goes onto it, so a person sees the
// files, the hooks that run as root and the data volume.
func hostFact(host pack.Host) string {
	files := []string{}
	for _, file := range host.Files {
		files = append(files, fmt.Sprintf("%s to %s mode %s", file.Source, file.Path,
			file.Mode))
	}
	hook := "no hook"
	if host.Hooks != nil && host.Hooks.AfterStart != "" {
		hook = "the hook " + host.Hooks.AfterStart + " as root after each start"
	}
	password := "no database password"
	if host.DatabasePasswordVariable != "" {
		password = "the database password in " + host.DatabasePasswordVariable
	}
	variables := []string{}
	for _, name := range slices.Sorted(maps.Keys(host.InstallEnvironment)) {
		variables = append(variables, name+"="+host.InstallEnvironment[name])
	}
	return fmt.Sprintf("%s on %s (%s), port %d, data volume of %d GiB at %s, files %s, %s, "+
		"%s, install variables %s", host.OS, host.InstanceType,
		pack.HostInstanceTypes[host.InstanceType], host.Port, host.Data.SizeGB, host.Data.Path,
		strings.Join(files, "; "), hook, password, listOrNone(variables))
}

// optionalFact names the groups of inputs that can stay empty, their inputs with the
// settings of the core, and the choice without a value. A host pack has no setting: a
// person gives its inputs with the addition or later (docs/PACKS.md E.12).
func optionalFact(app pack.Pack) string {
	facts := []string{}
	for _, group := range app.Deploy.OptionalGroups {
		alternatives := []string{}
		for _, input := range app.Deploy.Inputs {
			if input.Group != group.Group {
				continue
			}
			where := input.Setting(app.Name)
			if app.IsHost() {
				where = "with Add or Give a licence"
			}
			alternatives = append(alternatives, fmt.Sprintf("%s (%s, %s, %s)", input.Key,
				input.Title, input.Kind, where))
		}
		facts = append(facts, fmt.Sprintf("%s, or %s with no value",
			strings.Join(alternatives, " or "), group.Title))
	}
	return listOrNone(facts)
}

// deploymentFact says what the layer installs and where the core puts the files of it.
func deploymentFact(app pack.Pack) string {
	deploy := app.Deploy
	if app.IsHost() {
		return fmt.Sprintf("layer %s, variable %s, a machine of 40-platform and the steps "+
			"of %s, each step at most %d s, into %s/ of the platform repository", app.Layer,
			app.VersionVariable, app.Layer, deploy.HelmTimeout(), app.PlatformDir())
	}
	parts := []string{"layer " + app.Layer, "variable " + app.VersionVariable}
	for name, dir := range map[string]string{"chart": deploy.Chart, "values": deploy.Values,
		"extras": deploy.Extras} {
		if dir != "" {
			parts = append(parts, name+" "+dir)
		}
	}
	slices.Sort(parts[2:])
	parts = append(parts, fmt.Sprintf("Helm timeout %d s", deploy.HelmTimeout()))
	if deploy.WorkloadsNamespace {
		parts = append(parts, "a namespace for workloads")
	}
	return strings.Join(parts, ", ") + ", into " + app.PlatformDir() + "/ of the platform " +
		"repository"
}

// settingsFact returns each setting with its bounds, its Helm value and its default.
func settingsFact(settings []pack.Setting) string {
	facts := []string{}
	for _, setting := range settings {
		bounds := setting.Type
		if setting.Type == pack.SettingNumber {
			bounds = fmt.Sprintf("%d to %d", *setting.Min, *setting.Max)
		}
		facts = append(facts, fmt.Sprintf("%s %s (%s, default %s)", setting.Variable, bounds,
			setting.Value, setting.Default))
	}
	return listOrNone(facts)
}

// routeFact says which requests the route of the gateway sends to the application.
func routeFact(route pack.Route) string {
	target := fmt.Sprintf("service %s port %d", route.Service, route.Port)
	if route.Service == "" {
		target = "the host"
	}
	parts := []string{target, "every path"}
	if route.Paths != nil {
		parts[1] = "paths " + strings.Join(route.Paths, " ")
	}
	switch {
	case route.TimeoutSeconds == nil:
		parts = append(parts, "the request timeout of the gateway")
	case *route.TimeoutSeconds == 0:
		parts = append(parts, "no request timeout")
	default:
		parts = append(parts, fmt.Sprintf("request timeout %d s", *route.TimeoutSeconds))
	}
	if route.Hostname {
		parts = append(parts, "a host name of its own")
	}
	if route.Wildcard {
		parts = append(parts, "every name below it")
	}
	return strings.Join(parts, ", ")
}

// inputsFact returns what a person must give when the pack is installed: for each need its
// alternatives, each with its title, its kind and the setting of the core that holds it.
func inputsFact(app pack.Pack) string {
	needs := []string{}
	for _, need := range app.Deploy.InputNeeds() {
		alternatives := []string{}
		for _, input := range need {
			kind := input.Kind
			if kind == pack.InputFile {
				kind += " in base64"
			}
			alternatives = append(alternatives, fmt.Sprintf("%s (%s, %s, %s)", input.Key,
				input.Title, kind, input.Setting(app.Name)))
		}
		needs = append(needs, strings.Join(alternatives, " or "))
	}
	for _, input := range app.Deploy.Inputs {
		if input.Kind == pack.InputGenerated {
			needs = append(needs, generatedFact(app.Name, input))
		}
	}
	if len(needs) == 0 {
		return "none"
	}
	if app.IsHost() {
		return strings.Join(needs, "; ") + "; into the parameters below " +
			"/clanker-host/<env>/" + app.Name + "/inputs/, which the step licence reads"
	}
	return strings.Join(needs, "; ") + "; into the Secret " + app.Name + "-inputs"
}

// generatedFact describes a generated input of the pack name: who makes it, how a person
// reads it, and the sign-in that checks it before the dashboard shows it.
func generatedFact(name string, input pack.Input) string {
	check := "shown without a check"
	if s := input.SignIn; s != nil {
		check = fmt.Sprintf("shown after POST %s signs in as %s (status %d)", s.Path, s.User,
			s.Status)
	}
	return fmt.Sprintf("%s (%s, made by the core, clanker password --pack %s, %s)", input.Key,
		input.Title, name, check)
}

// recordsFact returns each release record with the chart that it pins, so a person sees
// the digests.
func recordsFact(app pack.Pack) string {
	facts := []string{}
	for _, version := range app.RecordVersions() {
		record, _ := app.Record(version)
		if app.IsHost() {
			facts = append(facts, fmt.Sprintf("%s (%s)", version, packagesFact(record)))
			continue
		}
		chart := "the chart of deploy.chart"
		switch {
		case record.Chart != "":
			chart = fmt.Sprintf("%s sha256 %s", record.Chart, record.ChartSHA256)
		case record.ChartRepository != "":
			chart = fmt.Sprintf("%s %s %s %s", record.ChartRepository, record.ChartName,
				record.ChartVersion, record.ChartDigest)
		}
		if *record.SchemaChange {
			chart += ", schema change"
		}
		facts = append(facts, fmt.Sprintf("%s (%s)", version, chart))
	}
	return listOrNone(facts)
}

// packagesFact returns the packages and runtimes of a host record with their hashes.
func packagesFact(record pack.Record) string {
	facts := []string{}
	for _, item := range record.Packages {
		facts = append(facts, fmt.Sprintf("%s %s %s sha256 %s", item.Name, item.Arch, item.URL,
			item.SHA256))
	}
	for _, runtime := range record.Runtimes {
		facts = append(facts, fmt.Sprintf("runtime %s %s %s %s sha256 %s", runtime.Name,
			runtime.Version, runtime.Arch, runtime.URL, runtime.SHA256))
	}
	if *record.SchemaChange {
		facts = append(facts, "schema change")
	}
	return strings.Join(facts, ", ")
}

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}

// componentFacts returns each component with its deployment: "api (shop-api)".
func componentFacts(app pack.Pack) []string {
	facts := []string{}
	for _, component := range app.Components {
		facts = append(facts, fmt.Sprintf("%s (%s)", component.Name,
			component.Workload+component.Unit))
	}
	return facts
}

// checkFacts returns each check with what passes it. A pack sets the path and the status,
// so a person must see them.
func checkFacts(app pack.Pack) []string {
	facts := []string{}
	for _, check := range app.Checks {
		fact := fmt.Sprintf("%s %s %d", check.Name, check.Path, check.PassStatus())
		if check.Primary {
			fact += " (primary)"
		}
		facts = append(facts, fact)
	}
	return facts
}

// versionFact says where the monitor reads the version that runs.
func versionFact(app pack.Pack) string {
	if app.AppVersion.Source == pack.VersionLayer {
		return pack.VersionLayer + ", the version output of the layer; no running version " +
			"is read"
	}
	if app.AppVersion.Source == pack.VersionImage {
		return fmt.Sprintf("%s, the tag of each instance of %s, from the collector",
			pack.VersionImage, app.AppVersion.Component)
	}
	return fmt.Sprintf("%s %s", app.AppVersion.Source, app.AppVersion.Path)
}

// diagnosticsFact says what a debug session reads.
func diagnosticsFact(app pack.Pack) string {
	if app.IsHost() {
		return fmt.Sprintf("%d reads, with Run Command on the host", len(app.Diagnostics))
	}
	return fmt.Sprintf("%d reads, and the state of the pods and the deployments",
		len(app.Diagnostics))
}

func incidentFact(app pack.Pack) string {
	if app.Incident == nil {
		return "no mitigation without a diagnosis of a model"
	}
	return fmt.Sprintf("%s on %s without a diagnosis of a model", app.Incident.Runbook,
		app.Incident.Component)
}

func packImport(ctx context.Context, args []string, out io.Writer) error {
	request := packstore.Request{}
	flags := flag.NewFlagSet("clanker pack import", flag.ContinueOnError)
	flags.StringVar(&request.Tag, "tag", "", "tag of the version to import")
	flags.StringVar(&request.Dir, "dir", "", "directory of the pack in the repository")
	flags.StringVar(&request.DataDir, "data", "", "data directory of the control plane")
	// The address can stand before the flags or after them.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		request.URL, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if request.URL == "" && flags.NArg() == 1 {
		request.URL = flags.Arg(0)
	}
	if request.URL == "" || request.Tag == "" {
		return fmt.Errorf("clanker pack import needs an address and --tag\n\n%s", packUsage)
	}
	var err error
	if request.DataDir, err = packDataDir(request.DataDir); err != nil {
		return err
	}
	result, err := packstore.Import(ctx, request)
	if err != nil {
		return err
	}
	state := "imported"
	if result.Existed {
		state = "is on this machine already, with the same files"
	}
	fmt.Fprintf(out, "pack     %s %s %s\n", result.Pack.Name, result.Pack.Version, state)
	fmt.Fprintf(out, "source   %s tag %s commit %s\n", result.Lock.URL, result.Lock.Tag,
		result.Lock.Commit)
	fmt.Fprintf(out, "sha256   %s\n", result.Lock.SHA256)
	fmt.Fprintf(out, "dir      %s\n", result.Dir)
	fmt.Fprintf(out, "start    clanker up --pack %s\n", result.Dir)
	return nil
}

// packDataDir returns the data directory as the other commands choose it: .clanker in a
// checkout, and the directory in the home of the person for a released binary.
func packDataDir(given string) (string, error) {
	if given == "" {
		given = ".clanker"
		if bundle.Present() {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("find the home directory for the data directory: %w; "+
					"set --data", err)
			}
			given = filepath.Join(home, ".clanker")
		}
	}
	return filepath.Abs(given)
}
