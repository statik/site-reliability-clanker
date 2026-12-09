package orchestrator

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/layerpreview"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
)

// rehearsalTimeout bounds the rehearsal of one plan. The plan holds the lock of its
// environment, and IAM throttles the simulator.
const rehearsalTimeout = 3 * time.Minute

// rehearse asks the hook Rehearse whether the applier role of the layer may make the calls
// of the apply of a plan on AWS, and writes the answer into the log of the plan job and the
// audit log. A plan that changes nothing, a core without the hook and a target other than
// AWS get no rehearsal. A rehearsal never fails the plan.
func (o *Orchestrator) rehearse(ctx context.Context, wi WorkItem, layer string,
	facts planfacts.Facts, log io.Writer) *permtable.Rehearsal {
	if !o.canRehearse(wi.Env) || !facts.HasChanges() {
		return nil
	}
	rehearsal := o.rehearseChanges(ctx, wi, layer, changesOf(facts))
	writeRehearsal(log, rehearsal)
	o.emitRehearsal(wi, layer, rehearsal, false)
	return &rehearsal
}

// rehearsePreview rehearses the apply of a layer that is planned at apply time, from the
// resources of its preview as creates: such a layer has no plan before the approval. A
// preview with an error, and a preview without resources, get no rehearsal.
func (o *Orchestrator) rehearsePreview(ctx context.Context, wi WorkItem,
	preview layerpreview.Preview) *permtable.Rehearsal {
	if !o.canRehearse(wi.Env) || preview.Error != "" || len(preview.Resources) == 0 {
		return nil
	}
	changes := make([]permtable.Change, 0, len(preview.Resources))
	for _, resource := range preview.Resources {
		changes = append(changes, permtable.Change{Type: resource.Type, Action: "create",
			Address: resource.Address})
	}
	rehearsal := o.rehearseChanges(ctx, wi, preview.Layer, changes)
	o.emitRehearsal(wi, preview.Layer, rehearsal, true)
	return &rehearsal
}

// canRehearse tells whether the core can rehearse the applies of an environment: it has the
// hook, and the environment is on AWS.
func (o *Orchestrator) canRehearse(env string) bool {
	return o.Hooks.Rehearse != nil && o.Envs[env].Cloud == awsCloud
}

// rehearseChanges reads the permission table at the commit of the work item and asks the
// hook about the apply of the changes in the layer. A table that cannot be read gives a
// rehearsal with the error.
func (o *Orchestrator) rehearseChanges(ctx context.Context, wi WorkItem, layer string,
	changes []permtable.Change) permtable.Rehearsal {
	table, err := o.permissionTable(wi.Commit)
	if err != nil {
		return permtable.Rehearsal{Role: "applier-" + layer, Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, rehearsalTimeout)
	defer cancel()
	return o.Hooks.Rehearse(ctx, o.Envs[wi.Env], layer, table, changes)
}

// emitRehearsal records a rehearsal in the audit log. preview is true for the rehearsal of
// a layer that is planned at apply time.
func (o *Orchestrator) emitRehearsal(wi WorkItem, layer string, rehearsal permtable.Rehearsal,
	preview bool) {
	o.emit(audit.Event{Type: "plan.rehearsed", Actor: "orchestrator", Env: wi.Env,
		Layer: layer, WorkItem: wi.ID, Summary: rehearsalSummary(layer, rehearsal),
		Data: map[string]any{"role": rehearsal.Role, "calls": rehearsal.Calls,
			"refusals": refusalTexts(rehearsal), "unchecked": rehearsal.Unchecked,
			"guessed": rehearsal.Guessed,
			"error":   rehearsal.Error, "preview": preview}})
}

// permissionTable reads the permission table of the platform code at a commit.
func (o *Orchestrator) permissionTable(commit string) (permtable.Table, error) {
	text, err := o.Forge.ReadFile(PlatformRepo, commit, permtable.Path)
	if err != nil {
		return permtable.Table{}, fmt.Errorf("the platform code at %s has no permission "+
			"table %s: %w", shortCommit(commit), permtable.Path, err)
	}
	return permtable.Parse([]byte(text), permtable.Path)
}

func shortCommit(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

func changesOf(facts planfacts.Facts) []permtable.Change {
	changes := make([]permtable.Change, 0, len(facts.Resources))
	for _, resource := range facts.Resources {
		changes = append(changes, permtable.Change{Type: resource.Type,
			Action: string(resource.Action), Address: resource.Address})
	}
	return changes
}

func refusalTexts(rehearsal permtable.Rehearsal) []string {
	texts := []string{}
	for _, refusal := range rehearsal.Refusals {
		texts = append(texts, refusal.Text)
	}
	return texts
}

func rehearsalSummary(layer string, rehearsal permtable.Rehearsal) string {
	if rehearsal.Error != "" && rehearsal.Calls == 0 {
		return fmt.Sprintf("The permissions of the apply of %s were not rehearsed: %s", layer,
			rehearsal.Error)
	}
	return fmt.Sprintf("Rehearsal of the apply of %s: IAM got %d calls of %s and would "+
		"refuse %d", layer, rehearsal.Calls, rehearsal.Role, len(rehearsal.Refusals))
}

// writeRehearsal writes the rehearsal into the log of the plan job.
func writeRehearsal(log io.Writer, rehearsal permtable.Rehearsal) {
	fmt.Fprintf(log, "\npermissions: the IAM simulator got %d calls of %s\n", rehearsal.Calls,
		rehearsal.Role)
	for _, refusal := range rehearsal.Refusals {
		fmt.Fprintf(log, "permissions: %s\n", refusal.Text)
	}
	if len(rehearsal.Unchecked) > 0 {
		fmt.Fprintf(log, "permissions: the permission table has no entry of the applier for "+
			"%s, so these resources were not rehearsed\n",
			strings.Join(rehearsal.Unchecked, ", "))
	}
	if len(rehearsal.Guessed) > 0 {
		fmt.Fprintf(log, "permissions: %s\n", guessedText(rehearsal.Guessed))
	}
	if rehearsal.Error != "" {
		fmt.Fprintf(log, "permissions: not rehearsed in full: %s\n", rehearsal.Error)
	}
}

// permissionWarnings returns the warnings of the rehearsals of the current plans of a work
// item, and of the previews of its layers that are planned at apply time. When they cannot
// be read, the one warning says so.
func (o *Orchestrator) permissionWarnings(workItem string) []string {
	plans, err := o.Plans(workItem, false)
	if err != nil {
		return []string{"The core could not read the rehearsals of the plans: " + err.Error()}
	}
	previews, err := o.Previews(workItem)
	if err != nil {
		return []string{"The core could not read the rehearsals of the previews: " + err.Error()}
	}
	return append(rehearsalWarnings(plans), previewWarnings(previews)...)
}

// rehearsalWarnings returns the warnings of the rehearsals of the plans for the approver:
// each call that IAM would refuse, and each rehearsal that did not run in full.
func rehearsalWarnings(plans []Plan) []string {
	warnings := []string{}
	for _, plan := range plans {
		warnings = append(warnings, warningsOf("Layer "+plan.Layer, plan.Rehearsal)...)
	}
	return warnings
}

// previewWarnings is rehearsalWarnings for the layers that are planned at apply time.
func previewWarnings(previews []layerpreview.Preview) []string {
	warnings := []string{}
	for _, preview := range previews {
		warnings = append(warnings, warningsOf("Layer "+preview.Layer+" (planned at apply "+
			"time)", preview.Rehearsal)...)
	}
	return warnings
}

// warningsOf returns the warnings of one rehearsal, each starting with the name of the layer.
func warningsOf(name string, rehearsal *permtable.Rehearsal) []string {
	if rehearsal == nil {
		return nil
	}
	var warnings []string
	for _, refusal := range rehearsal.Refusals {
		warnings = append(warnings, fmt.Sprintf("%s: %s", name, refusal.Text))
	}
	if len(rehearsal.Guessed) > 0 {
		warnings = append(warnings, fmt.Sprintf("%s: %s", name, guessedText(rehearsal.Guessed)))
	}
	if rehearsal.Error != "" {
		warnings = append(warnings, fmt.Sprintf("%s: the permissions of the apply were not "+
			"rehearsed in full: %s", name, rehearsal.Error))
	}
	return warnings
}

// guessedText says that the permissions of some calls were not rehearsed in full.
func guessedText(actions []string) string {
	return "The permissions of this apply were not rehearsed in full: the table only guesses " +
		"the ARN on which AWS tests " + strings.Join(actions, ", ") + ", so the simulator " +
		"can pass a call that the policies refuse"
}
