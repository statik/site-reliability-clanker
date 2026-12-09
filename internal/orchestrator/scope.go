package orchestrator

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
)

// The scope of a change in the application layer (docs/PACKS.md C.2). A change of only the
// files of some packs may change the modules of those packs and nothing else of the layer:
// a plan that changes another address fails. Any other change of the layer may change each
// pack.

// AppLayer is the layer that deploys the application packs.
const AppLayer = "50-app"

// appsDir holds the deploy files of each pack in the platform repository.
const appsDir = "apps/"

// errOutsideScope means that a plan changes an address outside the packs of its work item.
var errOutsideScope = errors.New("the plan changes an address outside its packs")

// tfvarsLine is a line of a tfvars file that sets one variable.
var tfvarsLine = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)\s*=`)

// changeScope returns the packs whose files the changed paths of a work item touch in the
// application layer, and whether the paths touch a file of that layer that belongs to no
// pack: a stack file, the module of the layer, or a line of a variable of the core.
func (o *Orchestrator) changeScope(wi WorkItem, paths []string) ([]string, bool, error) {
	cloud := o.Envs[wi.Env].Cloud
	stack := "platform/stacks/" + cloud + "/" + AppLayer + "/"
	packs, shared := []string{}, false
	add := func(name string) {
		if !slices.Contains(packs, name) {
			packs = append(packs, name)
		}
	}
	for _, changed := range paths {
		switch {
		case packDeployFile(changed) != "":
			add(packDeployFile(changed))
		case changed == stack+applayer.VarsFile:
			names, common, err := o.varsScope(wi, changed)
			if err != nil {
				return nil, false, err
			}
			for _, name := range names {
				add(name)
			}
			shared = shared || common
		case strings.HasPrefix(changed, stack):
			name, isPack := packFile(strings.TrimPrefix(changed, stack))
			if isPack {
				add(name)
			} else {
				shared = true
			}
		case strings.HasPrefix(changed, "platform/modules/shared/app/"):
			shared = true
		}
	}
	slices.Sort(packs)
	return packs, shared, nil
}

// packDeployFile returns the name of the pack of a deploy file, a file below apps/<name>/
// of the platform repository, or "" for another path.
func packDeployFile(changed string) string {
	rest, ok := strings.CutPrefix(changed, appsDir)
	if !ok {
		return ""
	}
	name, _, inside := strings.Cut(rest, "/")
	if !inside {
		return ""
	}
	return name
}

// packFile returns the name of the pack of a generated file of the stack of the layer.
func packFile(name string) (string, bool) {
	if strings.Contains(name, "/") || !strings.HasPrefix(name, "app-") ||
		path.Ext(name) != ".tf" {
		return "", false
	}
	return strings.TrimSuffix(strings.TrimPrefix(name, "app-"), ".tf"), true
}

// varsScope compares the tfvars file of the layer at the base and the head of a work item.
// It returns the packs whose variables changed, and whether another line changed.
func (o *Orchestrator) varsScope(wi WorkItem, file string) ([]string, bool, error) {
	before, err := o.varsLines(wi.BaseCommit, file)
	if err != nil {
		return nil, false, err
	}
	after, err := o.varsLines(wi.Commit, file)
	if err != nil {
		return nil, false, err
	}
	owners := o.variableOwners()
	packs, shared := []string{}, false
	for name := range unionKeys(before, after) {
		if before[name] == after[name] {
			continue
		}
		owner, ok := owners[name]
		if !ok {
			shared = true
			continue
		}
		if !slices.Contains(packs, owner) {
			packs = append(packs, owner)
		}
	}
	return packs, shared, nil
}

// varsLines returns the lines of a tfvars file at a commit by the variable that each sets.
// A file that is not there has none.
func (o *Orchestrator) varsLines(commit, file string) (map[string]string, error) {
	lines := map[string]string{}
	if commit == "" {
		return lines, nil
	}
	text, err := o.Forge.ReadFile(PlatformRepo, commit, file)
	if errors.Is(err, forge.ErrFileNotFound) {
		return lines, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", file, commit, err)
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if match := tfvarsLine.FindStringSubmatch(line); match != nil {
			lines[match[1]] = strings.Join(strings.Fields(line), " ")
		}
	}
	return lines, nil
}

// unionKeys returns the keys of two maps.
func unionKeys(a, b map[string]string) map[string]bool {
	keys := map[string]bool{}
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	return keys
}

// variableOwners returns the pack of each variable of the layer: the version variable and
// the settings of each pack of the catalog.
func (o *Orchestrator) variableOwners() map[string]string {
	owners := map[string]string{}
	for name, entry := range o.Catalog {
		owners[entry.Pack.VersionVariable] = name
		for _, s := range entry.Pack.Deploy.Settings {
			owners[s.Variable] = name
		}
	}
	return owners
}

// packsOfChange returns the packs of a work item of a pull request: the packs whose files
// alone it changes in the application layer, or none when it changes no file of that layer
// or a file of no pack. A work item that adds or removes a pack keeps its pack.
func (o *Orchestrator) packsOfChange(wi WorkItem, paths []string) ([]string, error) {
	if wi.Kind == KindPackAdd || wi.Kind == KindPackRemove {
		return wi.Packs, nil
	}
	packs, shared, err := o.changeScope(wi, paths)
	if err != nil || shared {
		return nil, err
	}
	return packs, nil
}

// checkScope refuses a plan of a work item that changes an address outside its packs: in
// the application layer the modules of its packs, and for new inputs of a host pack only
// its step licence; in 40-platform, for the addition or the removal of a pack, the objects
// of that pack, the machine of a host pack and the configuration of the collector, and for
// new inputs of packs, only the Secret <name>-inputs of each.
func (o *Orchestrator) checkScope(wi WorkItem, layer string, facts planfacts.Facts) error {
	allowed := o.scopeAddresses(wi, layer)
	if allowed == nil {
		return nil
	}
	for _, change := range facts.Resources {
		if !slices.ContainsFunc(allowed, func(prefix string) bool {
			return strings.HasPrefix(change.Address, prefix)
		}) {
			return fmt.Errorf("%w %s: %s %s", errOutsideScope, strings.Join(wi.Packs, ", "),
				change.Action, change.Address)
		}
	}
	return nil
}

// scopeAddresses returns the prefixes of the addresses that a plan of the layer of a work
// item may change, or nil when the plan has the whole layer.
func (o *Orchestrator) scopeAddresses(wi WorkItem, layer string) []string {
	if len(wi.Packs) == 0 {
		return nil
	}
	switch {
	case layer == AppLayer && wi.Kind == KindPackInputs:
		return o.hostInputsScope(wi.Packs)
	case layer == AppLayer:
		return appScope(wi.Packs)
	case layer == pack.TargetsLayer && (wi.Kind == KindPackAdd || wi.Kind == KindPackRemove):
		return packChangeScope(wi.Packs)
	case layer == pack.TargetsLayer && wi.Kind == KindPackInputs:
		return inputsScope(wi.Packs)
	}
	return nil
}

// appScope returns the addresses of the modules of the packs in the application layer.
func appScope(packs []string) []string {
	prefixes := []string{}
	for _, name := range packs {
		prefixes = append(prefixes, "module.app_"+name+".")
	}
	return prefixes
}

// packChangeScope returns the addresses in 40-platform that the addition or the removal of
// the packs changes: their objects, the machine of a host pack, the rights of the identities
// in their namespaces and the configuration of the collector.
func packChangeScope(packs []string) []string {
	prefixes := []string{"module.platform.kubernetes_config_map_v1.collector",
		"module.platform.kubernetes_deployment_v1.collector"}
	for _, name := range packs {
		key := `["` + name + `"]`
		prefixes = append(prefixes, "module.platform.module.pack"+key+".",
			"module.host"+key+".", "kubernetes_role_v1.runbook"+key,
			"kubernetes_role_binding_v1.runbook"+key, "kubernetes_role_binding_v1.debugger"+key)
	}
	return prefixes
}
