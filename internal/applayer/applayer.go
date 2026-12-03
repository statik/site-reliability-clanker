// Package applayer writes the parts of the layers that come from the manifests of the packs
// of an environment (docs/PACKS.md part C). OpenTofu needs declared names, so for each
// target the stack of the application layer has a file app-<name>.tf for each pack, with
// its variables, its module app_<name> and its URL and version outputs. The package also
// writes the lines of the packs in terraform.tfvars of the layer, the lines packs and
// workloads_namespaces of 40-platform, the line hosts of 40-platform on AWS, and moved.tf of
// 40-platform, which moves the objects of a layer of one pack into the module of that pack.
//
// A pack of deploy.kind host runs on a machine of its own, which only the layers on AWS
// make (docs/PACKS.md part E). Its files go into the stacks of AWS only.
//
// Every name and value that goes into a file comes from a pack that Load checked, so each
// is a name, a number or a path of a fixed pattern. The package starts no program: the
// core on a cloud seeds the platform repository with it.
package applayer

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/statik/site-reliability-clanker/internal/pack"
)

const (
	// VarsFile is the file of the values of a stack.
	VarsFile = "terraform.tfvars"
	// PlatformLayer is the layer whose packs line names the packs.
	PlatformLayer = "40-platform"
	// MovedFile is the generated file of 40-platform with the moves of the first pack.
	MovedFile = "moved.tf"
)

// AppFile returns the name of the generated file of a pack in the stack of its layer.
func AppFile(name string) string { return "app-" + name + ".tf" }

// isAppFile reports whether the name of a file of the stack of the application layer is a
// generated file of a pack, or app.tf of the layout of one pack.
func isAppFile(name string) bool {
	return name == "app.tf" || strings.HasPrefix(name, "app-") && strings.HasSuffix(name, ".tf")
}

//go:embed app.tf.tmpl
var appTemplate string

//go:embed moved.tf.tmpl
var movedTemplate string

//go:embed host.tf.tmpl
var hostTemplate string

// HostCloud is the only target whose layers make the machine of a host pack.
const HostCloud = "aws"

var (
	funcs  = template.FuncMap{"quote": quote, "list": list}
	render = template.Must(template.New("app").Funcs(funcs).Parse(appTemplate))
	moves  = template.Must(template.New("moved").Funcs(funcs).Parse(movedTemplate))
	hosts  = template.Must(template.New("host").Funcs(funcs).Parse(hostTemplate))
	// assignment is a line of a tfvars file that sets one variable on one line.
	assignment    = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)\s*=\s*(\S.*)$`)
	packsLine     = regexp.MustCompile(`(?m)^(packs\s*=\s*)\[[^\]\n]*\]$`)
	workloadsLine = regexp.MustCompile(`(?m)^workloads_namespaces\s*=.*(\n|$)`)
	hostsLine     = regexp.MustCompile(`(?m)^hosts\s*=.*(\n|$)`)
	hostEntry     = regexp.MustCompile(`"([a-z][a-z0-9-]{0,30})"\s*=\s*\{\s*` +
		`instance_type\s*=\s*"([a-z0-9.]{1,20})"\s*,\s*data_gb\s*=\s*([0-9]{1,5})\s*\}`)
	errNoPacks      = errors.New("an environment has at least one pack")
	errOtherLayers  = errors.New("the packs of an environment deploy in one layer")
	errNoRoute      = errors.New("the pack has no deploy.route")
	errNoLayerStack = errors.New("the platform has no stack of the layer of the packs")
	errHostTarget   = errors.New("a pack of deploy.kind host runs on a machine of its own, " +
		"which only the layers of the target " + HostCloud + " make")
)

// Installed is a pack of an environment as the layers deploy it.
type Installed struct {
	Pack pack.Pack
	// Hostname says that the route of the pack has the host name <name>.<app_domain> of
	// the target although its manifest asks for none (docs/PACKS.md C.3).
	Hostname bool
}

// Place returns the packs of a new environment, in the order of their installation, with
// their routes: the first pack whose manifest asks for no host name gets the address of
// the gateway, and each other pack gets a host name.
func Place(packs []pack.Pack) []Installed {
	placed := []Installed{}
	for _, p := range packs {
		placed = append(placed, Next(placed, p))
	}
	return placed
}

// Next returns the route of a pack that is added to the installed packs: a host name, unless
// its manifest asks for none and no installed pack routes without one.
func Next(installed []Installed, p pack.Pack) Installed {
	if p.Deploy.Route == nil || p.Deploy.Route.Hostname {
		return Installed{Pack: p}
	}
	taken := slices.ContainsFunc(installed, func(i Installed) bool { return !i.routesByHost() })
	return Installed{Pack: p, Hostname: taken}
}

// routesByHost reports whether the route of the pack has a host name of its own.
func (i Installed) routesByHost() bool {
	return i.Hostname || i.Pack.Deploy.Route != nil && i.Pack.Deploy.Route.Hostname
}

// Files returns the generated files of the packs by their path in the platform tree (the
// directory platform of the source files): for each target whose stack of the layer of the
// packs is in the tree, app-<name>.tf of each pack and terraform.tfvars of that stack, and
// terraform.tfvars and moved.tf of 40-platform. It reads the tfvars files of the tree.
func Files(packs []Installed, platform fs.FS) (map[string][]byte, error) {
	layer, err := layerOf(packs)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, cloud := range pack.Clouds {
		stack := path.Join("stacks", cloud, layer)
		if _, err := fs.Stat(platform, stack); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		placed := ForCloud(cloud, packs)
		if len(placed) == 0 {
			continue
		}
		if err := stackFiles(files, platform, cloud, stack, placed); err != nil {
			return nil, err
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%w %s for any target (%s)", errNoLayerStack, layer,
			strings.Join(pack.Clouds, ", "))
	}
	return files, nil
}

// ForCloud returns the packs that the layers of a target deploy: every pack on AWS, and the
// packs that are not host packs on the other targets.
func ForCloud(cloud string, packs []Installed) []Installed {
	if cloud == HostCloud {
		return packs
	}
	placed := []Installed{}
	for _, p := range packs {
		if !p.Pack.IsHost() {
			placed = append(placed, p)
		}
	}
	return placed
}

// stackFiles adds the generated files of one target to files.
func stackFiles(files map[string][]byte, platform fs.FS, cloud, stack string,
	packs []Installed) error {
	for i, p := range packs {
		data, err := AppTF(cloud, p, i == 0)
		if err != nil {
			return err
		}
		files[path.Join(stack, AppFile(p.Pack.Name))] = data
	}
	var err error
	layerVars := path.Join(stack, VarsFile)
	if files[layerVars], err = rewrite(platform, layerVars, packs, LayerVars); err != nil {
		return err
	}
	platformStack := path.Join("stacks", cloud, PlatformLayer)
	platformVars := path.Join(platformStack, VarsFile)
	if files[platformVars], err = rewrite(platform, platformVars, packs, PlatformVars); err != nil {
		return err
	}
	files[path.Join(platformStack, MovedFile)], err = MovedTF(cloud, packs[0].Pack.Name)
	return err
}

// layerOf returns the layer of the packs, which must be one.
func layerOf(packs []Installed) (string, error) {
	if len(packs) == 0 {
		return "", errNoPacks
	}
	layer := packs[0].Pack.Layer
	for _, p := range packs[1:] {
		if p.Pack.Layer != layer {
			return "", fmt.Errorf("%w: %s has %s, %s has %s", errOtherLayers,
				packs[0].Pack.Name, layer, p.Pack.Name, p.Pack.Layer)
		}
	}
	return layer, nil
}

// rewrite returns a file of the platform tree after change.
func rewrite(platform fs.FS, file string, packs []Installed,
	change func([]Installed, []byte) ([]byte, error)) ([]byte, error) {
	text, err := fs.ReadFile(platform, file)
	if err == nil {
		text, err = change(packs, text)
	}
	if err != nil {
		return nil, fmt.Errorf("write platform/%s for the packs %s: %w", file,
			strings.Join(names(packs), ", "), err)
	}
	return text, nil
}

// names returns the names of the packs.
func names(packs []Installed) []string {
	out := []string{}
	for _, p := range packs {
		out = append(out, p.Pack.Name)
	}
	return out
}

// layer holds the values of app-<name>.tf.
type layer struct {
	Name, Title, VersionVariable, URLOutput, ReleasePattern string
	// WorkloadsNamespace is the namespace <name>-workloads, or "".
	WorkloadsNamespace             string
	Values, Extras, Records, First bool
	TimeoutSeconds                 int
	Secrets                        []string
	Settings                       []setting
	Route                          route
}

type setting struct {
	Variable, Path string
	Number         bool
	Min, Max       int64
}

type route struct {
	Service string
	Port    int
	Paths   []string
	// Timeout is the HCL value of the request timeout: a number of seconds, or null.
	Timeout string
	// Hostname and Wildcard ask for the host names <name>.<app_domain> and
	// *.<name>.<app_domain>.
	Hostname, Wildcard bool
}

// AppTF returns app-<name>.tf of the stack of the layer of a pack on a target. The file of
// the first pack of the environment moves the module of the layout of one pack to its
// module. A host pack has its own template, on AWS only.
func AppTF(cloud string, p Installed, first bool) ([]byte, error) {
	app := p.Pack
	deploy := app.Deploy
	if app.IsHost() {
		return HostTF(cloud, app)
	}
	if deploy.Route == nil {
		return nil, fmt.Errorf("%w: %s", errNoRoute, app.Name)
	}
	values := layer{Name: app.Name, Title: app.Title, VersionVariable: app.VersionVariable,
		URLOutput: app.URLOutput, ReleasePattern: pack.ReleasePattern(),
		Values: deploy.Values != "", Extras: deploy.Extras != "", Records: app.HasRecords(),
		First:          first,
		TimeoutSeconds: deploy.HelmTimeout(), Secrets: deploy.Secrets,
		Route: route{Service: deploy.Route.Service, Port: deploy.Route.Port,
			Paths: deploy.Route.Paths, Timeout: "null", Hostname: p.routesByHost(),
			Wildcard: deploy.Route.Wildcard}}
	if deploy.Route.TimeoutSeconds != nil {
		values.Route.Timeout = strconv.Itoa(*deploy.Route.TimeoutSeconds)
	}
	if deploy.WorkloadsNamespace {
		values.WorkloadsNamespace = app.Name + pack.WorkloadsSuffix
	}
	for _, s := range deploy.Settings {
		entry := setting{Variable: s.Variable, Path: s.Value, Number: s.Type == pack.SettingNumber}
		if entry.Number {
			entry.Min, entry.Max = *s.Min, *s.Max
		}
		values.Settings = append(values.Settings, entry)
	}
	var out strings.Builder
	if err := render.Execute(&out, values); err != nil {
		return nil, fmt.Errorf("write %s: %w", AppFile(app.Name), err)
	}
	return []byte(Align(out.String())), nil
}

// movedObjects are the objects of the module platform that belonged to its one pack, before
// it had several. They are in the module pack now.
var movedObjects = []string{"kubernetes_namespace_v1.app", "kubernetes_namespace_v1.workloads",
	"kubernetes_persistent_volume_claim_v1.shared", "kubernetes_role_binding_v1.collector_view",
	"random_password.database", "kubernetes_secret_v1.database_job",
	"kubernetes_config_map_v1.database_job", "kubernetes_job_v1.database",
	"kubernetes_secret_v1.database"}

// movedRootObjects are the objects of the stack of a target that belonged to its one pack.
// They have one instance for each pack now.
var movedRootObjects = map[string][]string{"aws": {"kubernetes_role_v1.runbook",
	"kubernetes_role_binding_v1.runbook", "kubernetes_role_binding_v1.debugger"}}

// MovedTF returns moved.tf of the stack of 40-platform of a target. It moves the objects
// that the layer had for its one pack, before it had several, into the module of the first
// pack. A move whose object is not in the state does nothing.
func MovedTF(cloud, first string) ([]byte, error) {
	var out strings.Builder
	err := moves.Execute(&out, map[string]any{"Name": first, "Module": movedObjects,
		"Root": movedRootObjects[cloud]})
	if err != nil {
		return nil, fmt.Errorf("write %s of %s: %w", MovedFile, PlatformLayer, err)
	}
	return []byte(Align(out.String())), nil
}

// LayerVars returns terraform.tfvars of a stack of the layer of the packs: the lines of the
// given file that set a variable of the core, then for each pack the version of its first
// release and the default of each setting. It keeps no other line.
func LayerVars(packs []Installed, text []byte) ([]byte, error) {
	lines := []string{}
	core := pack.CoreVariables()
	for _, line := range strings.Split(string(text), "\n") {
		match := assignment.FindStringSubmatch(strings.TrimSpace(line))
		if match != nil && slices.Contains(core, match[1]) {
			lines = append(lines, match[1]+" = "+match[2])
		}
	}
	for _, p := range packs {
		packLines, err := PackVars(p.Pack)
		if err != nil {
			return nil, err
		}
		lines = append(lines, packLines...)
	}
	return []byte(Align(strings.Join(lines, "\n") + "\n")), nil
}

// PackVars returns the lines of a pack in terraform.tfvars of its layer: the version of its
// first release and the default of each setting.
func PackVars(app pack.Pack) ([]string, error) {
	lines := []string{app.VersionVariable + " = " + quote(app.Releases.First)}
	for _, s := range app.Deploy.Settings {
		value, err := settingDefault(s)
		if err != nil {
			return nil, err
		}
		lines = append(lines, s.Variable+" = "+value)
	}
	return lines, nil
}

// settingDefault returns the default of a setting as an HCL value.
func settingDefault(s pack.Setting) (string, error) {
	raw := string(s.Default)
	if s.Type == pack.SettingBool {
		value, err := strconv.ParseBool(raw)
		return strconv.FormatBool(value), err
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return "", fmt.Errorf("the default of the setting %s is %q, not a whole number",
			s.Variable, raw)
	}
	return strconv.FormatInt(value, 10), nil
}

// PlatformVars returns terraform.tfvars of 40-platform with the names of the packs in the
// line packs, the line workloads_namespaces after it when a pack asks for that namespace,
// and the line hosts after them when a pack is a host pack. The file must have the line
// packs exactly once. It keeps no other line workloads_namespaces or hosts; an entry of
// hosts for a pack that stays keeps its values.
func PlatformVars(packs []Installed, text []byte) ([]byte, error) {
	if found := len(packsLine.FindAll(text, -1)); found != 1 {
		return nil, fmt.Errorf("the file must set packs = [...] on one line; it does %d "+
			"times", found)
	}
	existing, err := existingHosts(text)
	if err != nil {
		return nil, err
	}
	workloads := []string{}
	for _, p := range packs {
		if p.Pack.Deploy.WorkloadsNamespace {
			workloads = append(workloads, p.Pack.Name)
		}
	}
	line := "${1}" + list(names(packs))
	if len(workloads) > 0 {
		line += "\nworkloads_namespaces = " + list(workloads)
	}
	if machines := hostsValue(packs, existing); machines != "" {
		line += "\nhosts = " + machines
	}
	text = workloadsLine.ReplaceAll(text, nil)
	text = hostsLine.ReplaceAll(text, nil)
	return []byte(Align(string(packsLine.ReplaceAll(text, []byte(line))))), nil
}

// quote returns a string as an HCL string literal. The values of a checked pack have no
// character to escape; the escapes keep any other value a plain literal.
func quote(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`,
		"${", "$${", "%{", "%%{")
	return `"` + replacer.Replace(value) + `"`
}

// list returns a list of strings as an HCL tuple.
func list(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quote(value)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
