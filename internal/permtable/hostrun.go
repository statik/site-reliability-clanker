package permtable

import (
	"regexp"
	"slices"
	"strings"
)

// hostRunResource is the resource of the entries of the command that runs a step of a host
// pack: `clanker host run`, from the local-exec provisioner of a host step.
const hostRunResource = "clanker host run"

// hostStep matches the address of a resource that runs `clanker host run` in 50-app: the
// resources terraform_data.host_step and terraform_data.licence of a host pack, in the
// module app_<pack> of the layer. The pack is the first group.
var hostStep = regexp.MustCompile(
	`^module\.app_([a-z0-9-]+)(?:\[[^\]]*\])?\.(?:module\.[^.]+\.)*` +
		`terraform_data\.(?:host_step|licence)(?:\[[^\]]*\])?$`)

// packPlaceholder stands for the name of a pack in the arn of an entry of `clanker host run`.
const packPlaceholder = "{pack}"

// hostRunEntries returns the entries of `clanker host run` that the changes of the host
// steps in the layer need: for each pack, the applier entries of the phases of the actions,
// with the name of the pack in place of {pack}.
func (t Table) hostRunEntries(layer string, changes []Change) []Entry {
	var found []Entry
	for _, pack := range hostStepPacks(layer, changes) {
		var runs []Change
		for _, change := range changes {
			if packOf(layer, change) == pack {
				runs = append(runs, Change{Type: hostRunResource, Action: change.Action})
			}
		}
		for _, entry := range t.Entries {
			if entry.ofApplier(layer) && entry.needed(runs) {
				found = append(found, entry.forPack(pack))
			}
		}
	}
	return found
}

// hostStepPacks returns the packs that have a host step among the changes, each once, in
// order of appearance.
func hostStepPacks(layer string, changes []Change) []string {
	var packs []string
	for _, change := range changes {
		pack := packOf(layer, change)
		if pack != "" && !slices.Contains(packs, pack) {
			packs = append(packs, pack)
		}
	}
	return packs
}

// packOf returns the pack of a change of a host step in 50-app, or "".
func packOf(layer string, change Change) string {
	if layer != "50-app" {
		return ""
	}
	match := hostStep.FindStringSubmatch(change.Address)
	if match == nil {
		return ""
	}
	return match[1]
}

// forPack returns a copy of the entry with the name of the pack in its arn and in its
// simulated form.
func (e Entry) forPack(pack string) Entry {
	e.ARN = strings.ReplaceAll(e.ARN, packPlaceholder, pack)
	if e.Simulate != nil {
		simulate := *e.Simulate
		simulate.ARN = strings.ReplaceAll(simulate.ARN, packPlaceholder, pack)
		e.Simulate = &simulate
	}
	return e
}
