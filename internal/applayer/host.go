package applayer

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/pack"
)

// hostLayer holds the values of app-<name>.tf of a host pack.
type hostLayer struct {
	Name, Title, VersionVariable, URLOutput, ReleasePattern string
	Port, TimeoutSeconds                                    int
	DataPath, PingPath, PrimaryPath, AfterStart             string
	PasswordVariable, InstallEnvironment                    string
	Units                                                   []string
	Files                                                   []pack.HostFile
	Inputs                                                  []pack.Input
}

// HostTF returns app-<name>.tf of a host pack: the module app_<name> of
// platform/modules/aws/host-app, which runs the steps of the pack on its host. It refuses
// any target but AWS. The step waits for the first check of the pack on the host.
func HostTF(cloud string, app pack.Pack) ([]byte, error) {
	if cloud != HostCloud {
		return nil, fmt.Errorf("%w: %s on %s", errHostTarget, app.Name, cloud)
	}
	host := app.Deploy.Host
	values := hostLayer{Name: app.Name, Title: app.Title, VersionVariable: app.VersionVariable,
		URLOutput: app.URLOutput, ReleasePattern: pack.ReleasePattern(), Port: host.Port,
		TimeoutSeconds: app.Deploy.HelmTimeout(), DataPath: host.Data.Path,
		PingPath: app.Checks[0].Path, PrimaryPath: app.PrimaryCheck().Path,
		PasswordVariable: host.DatabasePasswordVariable, Files: host.Files,
		InstallEnvironment: hclMap(host.InstallEnvironment), Inputs: app.Deploy.Inputs}
	if host.Hooks != nil {
		values.AfterStart = host.Hooks.AfterStart
	}
	for _, component := range app.Components {
		if component.Runtime == pack.RuntimeSystemd {
			values.Units = append(values.Units, component.Unit)
		}
	}
	var out strings.Builder
	if err := hosts.Execute(&out, values); err != nil {
		return nil, fmt.Errorf("write %s: %w", AppFile(app.Name), err)
	}
	return []byte(Align(out.String())), nil
}

// hclMap returns a map of strings as an HCL object on one line, with its keys in order.
func hclMap(values map[string]string) string {
	entries := []string{}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		entries = append(entries, quote(key)+" = "+quote(values[key]))
	}
	if len(entries) == 0 {
		return "{}"
	}
	return "{ " + strings.Join(entries, ", ") + " }"
}

// hostsValue returns the HCL value of the line hosts of 40-platform on AWS: the instance
// type and the size of the data volume of each host pack. A pack that has an entry in the
// line keeps it, because a person changes a machine there; a new pack gets the defaults of
// its manifest. It returns "" when no pack is a host pack.
func hostsValue(packs []Installed, line string) string {
	kept := map[string]string{}
	for _, match := range hostEntry.FindAllStringSubmatch(line, -1) {
		kept[match[1]] = hostMachine(match[2], match[3])
	}
	entries := []string{}
	for _, p := range packs {
		if !p.Pack.IsHost() {
			continue
		}
		machine, found := kept[p.Pack.Name]
		if !found {
			host := p.Pack.Deploy.Host
			machine = hostMachine(host.InstanceType, strconv.Itoa(host.Data.SizeGB))
		}
		entries = append(entries, quote(p.Pack.Name)+" = "+machine)
	}
	if len(entries) == 0 {
		return ""
	}
	return "{ " + strings.Join(entries, ", ") + " }"
}

func hostMachine(instanceType, dataGB string) string {
	return fmt.Sprintf("{ instance_type = %s, data_gb = %s }", quote(instanceType), dataGB)
}

// existingHosts returns the line hosts of a tfvars file, or "". The core writes the line on
// one line; a value on more lines is refused, because the core would keep only its first.
func existingHosts(text []byte) (string, error) {
	lines := hostsLine.FindAll(text, -1)
	if len(lines) == 0 {
		return "", nil
	}
	line := string(lines[0])
	if len(lines) > 1 || strings.Count(line, "{") != strings.Count(line, "}") {
		return "", fmt.Errorf("the file must set hosts = { ... } on one line, as the core " +
			"writes it")
	}
	return line, nil
}
