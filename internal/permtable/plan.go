package permtable

import (
	"slices"
	"strings"
)

// Change is one resource change of a plan: its OpenTofu type, its action as package
// planfacts names it (create, update, destroy or replace), and its address, such as
// module.app_connect-vm.terraform_data.host_step["install"].
type Change struct {
	Type    string
	Action  string
	Address string
}

// applyPhases are the phases of the table that the apply of a saved plan runs for each
// action of the plan. The apply reads each resource that it creates or changes back.
var applyPhases = map[string][]string{
	"create":  {"create", "read"},
	"update":  {"update", "read"},
	"destroy": {"delete"},
	"replace": {"delete", "create", "read"},
}

// ApplyEntries returns the entries of the applier of a layer that the apply of the changes
// needs: the state calls of the layer, and the entries of each changed resource type for
// the phases of its action. It also returns each AWS resource type of the changes that no
// such entry covers, which the table cannot check.
//
// The commands of the core have no resource type in a plan. The host steps of 50-app run
// `clanker host run`: their addresses select its entries, once for each pack (hostRunEntries).
// The other commands (`clanker host snapshot` and the others) are not returned.
func (t Table) ApplyEntries(layer string, changes []Change) (Table, []string) {
	selected := Table{}
	for _, entry := range t.Entries {
		if entry.ofApplier(layer) &&
			(slices.Contains(entry.Phases, "state") || entry.needed(changes)) {
			selected.Entries = append(selected.Entries, entry)
		}
	}
	selected.Entries = append(selected.Entries, t.hostRunEntries(layer, changes)...)
	return selected, t.unchecked(layer, changes)
}

// unchecked returns each AWS resource type of the changes that no entry of the applier of
// the layer covers.
func (t Table) unchecked(layer string, changes []Change) []string {
	var types []string
	for _, change := range changes {
		if strings.HasPrefix(change.Type, "aws_") && !slices.Contains(types, change.Type) &&
			!t.covers(layer, change) {
			types = append(types, change.Type)
		}
	}
	return types
}

// covers tells whether an entry of the applier of the layer covers a change.
func (t Table) covers(layer string, change Change) bool {
	for _, entry := range t.Entries {
		if entry.ofApplier(layer) && entry.needed([]Change{change}) {
			return true
		}
	}
	return false
}

// ofApplier tells whether the entry is a call of the applier of the layer.
func (e Entry) ofApplier(layer string) bool {
	return e.Layer == layer && slices.Contains(e.Roles, "applier")
}

// needed tells whether one of the changes runs a phase of the entry on its resource type.
func (e Entry) needed(changes []Change) bool {
	for _, change := range changes {
		if change.Type != e.Resource {
			continue
		}
		for _, phase := range applyPhases[change.Action] {
			if slices.Contains(e.Phases, phase) {
				return true
			}
		}
	}
	return false
}
