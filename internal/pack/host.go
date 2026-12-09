package pack

import (
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// The runtime on hosts that a layer makes (docs/PACKS.md part E). A pack of the kind
// DeployHost brings data: the packages and runtimes of each release, pinned by URL and
// SHA-256, its configuration files with placeholders of a fixed list, and hooks. The core
// brings the layer code that makes the machine and runs the steps on it.

// HostOSUbuntu2404 is the only operating system of a host.
const HostOSUbuntu2404 = "ubuntu-24.04"

// The limits of a host.
const (
	minHostDataGB  = 20
	maxHostDataGB  = 2000
	maxHostFiles   = 8
	minHostTimeout = 60
	maxHostTimeout = 3600
	sshPort        = 22
)

// The CPU architectures of a host, with the names of Debian packages.
const (
	ArchARM64 = "arm64"
	ArchAMD64 = "amd64"
)

// HostInstanceTypes are the instance types that a host can have, with their architecture.
// Each has 16 GiB of memory or more (docs/PACKS.md E.13).
var HostInstanceTypes = map[string]string{
	"r7g.large": ArchARM64, "t4g.xlarge": ArchARM64, "m7g.xlarge": ArchARM64,
	"r7i.large": ArchAMD64, "t3.xlarge": ArchAMD64, "m7i.xlarge": ArchAMD64,
}

// Kinds of a runtime of a host release.
const (
	// RuntimeDeb is a Debian package, installed with apt.
	RuntimeDeb = "deb"
	// RuntimeUVPython is uv, from its release archive, and the Python version that uv
	// installs.
	RuntimeUVPython = "uv-python"
)

// HostPlaceholders are the placeholders that a configuration file of a host can have. The
// layer replaces each with a value of the platform. @@RUNTIME_<NAME>@@ is the executable of
// the runtime <name> of the release.
var HostPlaceholders = []string{"SERVER_ADDRESS", "DATABASE_HOST", "DATABASE_PORT",
	"DATABASE_NAME", "DATABASE_USER", "DATABASE_SSLMODE", "DATA_PATH"}

// hostDataRoots are the directories below which the data volume of a host can be mounted.
var hostDataRoots = []string{"/var/lib/", "/srv/", "/opt/"}

// InstallEnvironment holds each variable that deploy.host.install_environment can set for
// the install of the packages of a host, with its allowed values. The owner decided the
// field and its only variable on #383. Posit's own image of Connect installs its package
// with this variable, so that the package does not start a trial of its licence manager; the
// step licence gives the licence. A variable of the list is the name of a vendor's package
// installer, so it is in the core and not in a pack.
var InstallEnvironment = map[string][]string{
	"RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION": {"1"},
}

var (
	absolutePathPattern = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
	fileModePattern     = regexp.MustCompile(`^0[0-7][0-7][0-7]$`)
	unitPattern         = regexp.MustCompile(`^[a-z0-9][a-z0-9_.@-]{0,62}\.(service|timer)$`)
	placeholderPattern  = regexp.MustCompile(`@@([A-Z][A-Z0-9_]{0,40})@@`)
	runtimeNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)
	runtimeVersion      = regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,3}$`)
	environmentPattern  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	packageURLPattern   = regexp.MustCompile(
		`^https://[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(/[A-Za-z0-9._~+-]+)+$`)
)

// Host is the machine and the software of a pack of the kind DeployHost.
type Host struct {
	// OS is HostOSUbuntu2404.
	OS string `json:"os"`
	// Port is the port that the application listens on, for the route and the firewall.
	Port int `json:"port"`
	// Data is the data volume of the host.
	Data HostData `json:"data"`
	// InstanceType is the default type, one of HostInstanceTypes.
	InstanceType string `json:"instance_type"`
	// Files are the configuration files of the pack that the host gets.
	Files []HostFile `json:"files"`
	// Hooks are scripts of the pack that the host runs as root at fixed points.
	Hooks *HostHooks `json:"hooks,omitempty"`
	// DatabasePasswordVariable is the variable of the environment of the units that holds
	// the password of the database role of the pack. The host reads the password from its
	// parameter and writes it into an environment file of the units; no file of the pack
	// and no plan holds it. Without it the units get no password.
	DatabasePasswordVariable string `json:"database_password_variable,omitempty"`
	// InstallEnvironment sets variables of the environment of the install of the packages,
	// each a name and a value of InstallEnvironment.
	InstallEnvironment map[string]string `json:"install_environment,omitempty"`
}

// HostData is the data volume of a host. It survives a new instance.
type HostData struct {
	// Path is the directory that the volume holds.
	Path string `json:"path"`
	// SizeGB is the default size of the volume.
	SizeGB int `json:"size_gb"`
}

// HostFile is one configuration file of a host.
type HostFile struct {
	// Source is the file in the pack, below host/.
	Source string `json:"source"`
	// Path is the file on the host, below /etc/.
	Path string `json:"path"`
	// Mode is the octal mode of the file, such as 0600.
	Mode string `json:"mode"`
}

// HostHooks are the scripts of a pack that a host runs as root.
type HostHooks struct {
	// AfterStart runs after each start of the units in a step, with FIRST_START=1 the
	// first time.
	AfterStart string `json:"after_start,omitempty"`
}

// HostPackage is one package of a host release: the application.
type HostPackage struct {
	Name   string `json:"name"`
	Arch   string `json:"arch"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// HostRuntime is one runtime of a host release, such as R or Python. A runtime installs
// beside the others and is never removed.
type HostRuntime struct {
	// Name names the runtime in the placeholder @@RUNTIME_<NAME>@@.
	Name string `json:"name"`
	// Kind is RuntimeDeb or RuntimeUVPython.
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Arch    string `json:"arch"`
	// URL and SHA256 pin the package, or the archive of uv for RuntimeUVPython.
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	// Executable is the program of the runtime on the host.
	Executable string `json:"executable"`
}

// IsHost reports whether the pack runs on a host that a layer makes.
func (p Pack) IsHost() bool { return p.Deploy.Kind == DeployHost }

// HostArch returns the architecture of the default instance type of a host pack.
func (p Pack) HostArch() string {
	if p.Deploy.Host == nil {
		return ""
	}
	return HostInstanceTypes[p.Deploy.Host.InstanceType]
}

// checkHostDeploy checks the deployment of a pack of the kind DeployHost. It reads no file.
func (p Pack) checkHostDeploy() error {
	deploy := p.Deploy
	if hasHelmFields(deploy) {
		return fmt.Errorf("deploy.kind %s has no chart, values, extras, build, settings, "+
			"secrets or workloads_namespace", DeployHost)
	}
	if outOfRange(deploy.TimeoutSeconds, minHostTimeout, maxHostTimeout) {
		return fmt.Errorf("deploy.timeout_seconds is %d; for a host it must be from %d to %d",
			*deploy.TimeoutSeconds, minHostTimeout, maxHostTimeout)
	}
	if deploy.Host == nil {
		return fmt.Errorf("deploy.kind %s needs deploy.host", DeployHost)
	}
	if err := checkHost(*deploy.Host); err != nil {
		return err
	}
	if err := checkInputs(deploy.Inputs, deploy.OptionalGroups); err != nil {
		return err
	}
	if err := checkHostInputs(deploy.Inputs); err != nil {
		return err
	}
	return checkHostRoute(deploy.Route)
}

// checkHostInputs checks that the inputs that a person gives to a host pack are a licence:
// at most one file, which the step licence writes into the data directory, and at most one
// text, a key that it activates (docs/PACKS.md E.12). A generated input goes to the hook.
func checkHostInputs(inputs []Input) error {
	seen := map[string]string{}
	for _, input := range inputs {
		if input.Kind == InputGenerated {
			continue
		}
		if other, found := seen[input.Kind]; found {
			return fmt.Errorf("the inputs %s and %s of a host have the kind %s: a host takes "+
				"one licence file and one licence key", other, input.Key, input.Kind)
		}
		seen[input.Kind] = input.Key
	}
	return nil
}

// hasHelmFields reports whether a deployment has a field of the kind DeployHelm.
func hasHelmFields(deploy Deploy) bool {
	return deploy.Chart != "" || deploy.Values != "" || deploy.Extras != "" ||
		deploy.Build != "" || len(deploy.Settings) > 0 || len(deploy.Secrets) > 0 ||
		deploy.WorkloadsNamespace
}

func checkHost(host Host) error {
	if err := checkHostMachine(host); err != nil {
		return err
	}
	if err := checkHostData(host.Data); err != nil {
		return err
	}
	if err := checkHostFiles(host.Files); err != nil {
		return err
	}
	if host.DatabasePasswordVariable != "" &&
		!environmentPattern.MatchString(host.DatabasePasswordVariable) {
		return fmt.Errorf("deploy.host.database_password_variable is %q; it must match %s",
			host.DatabasePasswordVariable, environmentPattern)
	}
	if host.Hooks != nil && !isHostSource(host.Hooks.AfterStart) {
		return fmt.Errorf("deploy.host.hooks.after_start is %q; it must be a file below "+
			"host/ of the pack", host.Hooks.AfterStart)
	}
	return checkInstallEnvironment(host.InstallEnvironment)
}

// checkInstallEnvironment refuses a variable or a value that InstallEnvironment does not
// list.
func checkInstallEnvironment(environment map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(environment)) {
		allowed, known := InstallEnvironment[name]
		if !known || !slices.Contains(allowed, environment[name]) {
			return fmt.Errorf("deploy.host.install_environment sets %s=%q; the core allows "+
				"only %s", name, environment[name], installEnvironmentText())
		}
	}
	return nil
}

// installEnvironmentText lists the variables of InstallEnvironment with their values.
func installEnvironmentText() string {
	allowed := []string{}
	for _, name := range slices.Sorted(maps.Keys(InstallEnvironment)) {
		allowed = append(allowed, fmt.Sprintf("%s=%s", name,
			strings.Join(InstallEnvironment[name], " or ")))
	}
	return strings.Join(allowed, ", ")
}

// checkHostMachine checks the system, the port and the instance type of a host.
func checkHostMachine(host Host) error {
	if host.OS != HostOSUbuntu2404 {
		return fmt.Errorf("deploy.host.os is %q; this version reads %q", host.OS,
			HostOSUbuntu2404)
	}
	if host.Port < 1 || host.Port > 65535 || host.Port == sshPort {
		return fmt.Errorf("deploy.host.port is %d; it must be from 1 to 65535 and not %d",
			host.Port, sshPort)
	}
	if _, known := HostInstanceTypes[host.InstanceType]; !known {
		return fmt.Errorf("deploy.host.instance_type is %q; it must be one of %s",
			host.InstanceType, strings.Join(instanceTypeNames(), ", "))
	}
	return nil
}

// checkHostData checks the path and the size of the data volume of a host.
func checkHostData(data HostData) error {
	if !belowOneOf(data.Path, hostDataRoots) {
		return fmt.Errorf("deploy.host.data.path is %q; it must be a directory below %s",
			data.Path, strings.Join(hostDataRoots, ", "))
	}
	if data.SizeGB < minHostDataGB || data.SizeGB > maxHostDataGB {
		return fmt.Errorf("deploy.host.data.size_gb is %d; it must be from %d to %d",
			data.SizeGB, minHostDataGB, maxHostDataGB)
	}
	return nil
}

func checkHostFiles(files []HostFile) error {
	if len(files) == 0 || len(files) > maxHostFiles {
		return fmt.Errorf("deploy.host.files must have 1 to %d files", maxHostFiles)
	}
	targets := []string{}
	for _, file := range files {
		if !isHostSource(file.Source) {
			return fmt.Errorf("the source %q of deploy.host.files must be a file below host/ "+
				"of the pack", file.Source)
		}
		if !belowOneOf(file.Path, []string{"/etc/"}) || slices.Contains(targets, file.Path) {
			return fmt.Errorf("the path %q of deploy.host.files must be a file below /etc/ "+
				"and be in the list one time", file.Path)
		}
		if !fileModePattern.MatchString(file.Mode) {
			return fmt.Errorf("the mode %q of %s must match %s: no setuid, setgid or sticky "+
				"bit", file.Mode, file.Path, fileModePattern)
		}
		targets = append(targets, file.Path)
	}
	return nil
}

// checkHostRoute checks the route of a host pack: the core makes the Service, so the route
// has no service and no port; the port is deploy.host.port.
func checkHostRoute(route *Route) error {
	if route == nil {
		return fmt.Errorf("deploy.route is required: the checks reach the application " +
			"through it")
	}
	if route.Service != "" || route.Port != 0 {
		return fmt.Errorf("deploy.route of a host has no service and no port: the core " +
			"makes the Service, and the port is deploy.host.port")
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

// isHostSource reports whether a path is a file of the pack below host/.
func isHostSource(source string) bool {
	return strings.HasPrefix(source, "host/") && pathPattern.MatchString(source) &&
		path.Clean(source) == source && !hasDotStep(source)
}

// belowOneOf reports whether an absolute path, with no "." or ".." step, is below one of the
// roots, each of which ends with /.
func belowOneOf(value string, roots []string) bool {
	if !absolutePathPattern.MatchString(value) || hasDotStep(value) {
		return false
	}
	for _, root := range roots {
		if strings.HasPrefix(value, root) && len(value) > len(root) {
			return true
		}
	}
	return false
}

// instanceTypeNames returns the names of HostInstanceTypes in order.
func instanceTypeNames() []string {
	names := make([]string, 0, len(HostInstanceTypes))
	for name := range HostInstanceTypes {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// checkHostFilesOfThePack checks that the files and hooks of a host pack exist, and that
// each configuration file has only placeholders of the fixed list.
func (p Pack) checkHostFilesOfThePack() error {
	host := p.Deploy.Host
	for _, source := range host.sources() {
		if info, err := fs.Stat(p.files, source); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("the manifest names %s, which is not a file of the pack", source)
		}
	}
	for _, file := range host.Files {
		if err := p.checkPlaceholders(file.Source); err != nil {
			return err
		}
	}
	return nil
}

// sources returns the files of the pack that a host gets: the configuration files and the
// hooks.
func (h Host) sources() []string {
	sources := []string{}
	for _, file := range h.Files {
		sources = append(sources, file.Source)
	}
	if h.Hooks != nil && h.Hooks.AfterStart != "" {
		sources = append(sources, h.Hooks.AfterStart)
	}
	return sources
}

// checkPlaceholders checks that a configuration file of a host has only placeholders of
// the fixed list.
func (p Pack) checkPlaceholders(source string) error {
	text, err := fs.ReadFile(p.files, source)
	if err != nil {
		return err
	}
	for _, match := range placeholderPattern.FindAllStringSubmatch(string(text), -1) {
		name := match[1]
		if !slices.Contains(HostPlaceholders, name) && !strings.HasPrefix(name, "RUNTIME_") {
			return fmt.Errorf("%s has the placeholder @@%s@@; the placeholders are %s and "+
				"@@RUNTIME_<NAME>@@", source, name, strings.Join(HostPlaceholders, ", "))
		}
	}
	return nil
}

// checkHostRecord checks the packages and runtimes of a record of a host pack. arch is the
// architecture of the default instance type: each record must have a package for it.
func checkHostRecord(record Record, arch string) error {
	if record.NamesChart() || record.ChartSHA256 != "" || hasRemoteFields(record) ||
		len(record.Values) > 0 {
		return fmt.Errorf("a record of a host pack has no chart and no values")
	}
	if err := checkHostPackages(record.Packages, arch); err != nil {
		return err
	}
	return checkHostRuntimes(record.Runtimes)
}

// checkHostPackages checks the packages of a host record, with one for arch.
func checkHostPackages(packages []HostPackage, arch string) error {
	if len(packages) == 0 {
		return fmt.Errorf("a record of a host pack needs packages")
	}
	seen := []string{}
	hasArch := false
	for _, item := range packages {
		if err := checkPinned("package "+item.Name, item.Name, item.Arch, item.URL,
			item.SHA256); err != nil {
			return err
		}
		key := item.Name + "/" + item.Arch
		if slices.Contains(seen, key) {
			return fmt.Errorf("the package %s for %s is in the record two times", item.Name,
				item.Arch)
		}
		seen, hasArch = append(seen, key), hasArch || item.Arch == arch
	}
	if !hasArch {
		return fmt.Errorf("the record has no package for %s, the architecture of the "+
			"instance type", arch)
	}
	return nil
}

func checkHostRuntimes(runtimes []HostRuntime) error {
	seen := []string{}
	for _, runtime := range runtimes {
		if !runtimeNamePattern.MatchString(runtime.Name) {
			return fmt.Errorf("the runtime %q must match %s", runtime.Name, runtimeNamePattern)
		}
		if runtime.Kind != RuntimeDeb && runtime.Kind != RuntimeUVPython {
			return fmt.Errorf("the runtime %s has the kind %q; this version reads %q or %q",
				runtime.Name, runtime.Kind, RuntimeDeb, RuntimeUVPython)
		}
		if !runtimeVersion.MatchString(runtime.Version) {
			return fmt.Errorf("the version %q of the runtime %s must match %s",
				runtime.Version, runtime.Name, runtimeVersion)
		}
		if !belowOneOf(runtime.Executable, []string{"/opt/", "/usr/"}) {
			return fmt.Errorf("the executable %q of the runtime %s must be below /opt/ or "+
				"/usr/", runtime.Executable, runtime.Name)
		}
		if err := checkPinned("runtime "+runtime.Name, runtime.Name, runtime.Arch,
			runtime.URL, runtime.SHA256); err != nil {
			return err
		}
		key := runtime.Name + "/" + runtime.Arch
		if slices.Contains(seen, key) {
			return fmt.Errorf("the runtime %s for %s is in the record two times",
				runtime.Name, runtime.Arch)
		}
		seen = append(seen, key)
	}
	return nil
}

// checkPinned checks the name, the architecture, the URL and the SHA-256 of a package or a
// runtime.
func checkPinned(what, name, arch, url, sum string) error {
	if name == "" || !namePattern.MatchString(strings.ReplaceAll(name, ".", "-")) {
		return fmt.Errorf("the %s has the name %q, which must match %s", what, name,
			namePattern)
	}
	if arch != ArchARM64 && arch != ArchAMD64 {
		return fmt.Errorf("the %s has the architecture %q; it must be %s or %s", what, arch,
			ArchARM64, ArchAMD64)
	}
	if !packageURLPattern.MatchString(url) || hasDotStep(strings.TrimPrefix(url, "https://")) {
		return fmt.Errorf("the %s has the URL %q; it must be an https:// URL with no query "+
			"and no \".\" or \"..\" step", what, url)
	}
	if !sha256Pattern.MatchString(sum) {
		return fmt.Errorf("the %s has the SHA-256 %q; it must be 64 hexadecimal digits in "+
			"lower case", what, sum)
	}
	return nil
}
