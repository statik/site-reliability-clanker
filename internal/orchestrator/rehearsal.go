package orchestrator

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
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
	env := o.Envs[wi.Env]
	if o.Hooks.Rehearse == nil || env.Cloud != awsCloud || !facts.HasChanges() {
		return nil
	}
	rehearsal := permtable.Rehearsal{Role: "applier-" + layer}
	table, err := o.permissionTable(wi.Commit)
	if err != nil {
		rehearsal.Error = err.Error()
	} else {
		ctx, cancel := context.WithTimeout(ctx, rehearsalTimeout)
		defer cancel()
		rehearsal = o.Hooks.Rehearse(ctx, env, layer, table, changesOf(facts))
	}
	writeRehearsal(log, rehearsal)
	o.emit(audit.Event{Type: "plan.rehearsed", Actor: "orchestrator", Env: wi.Env,
		Layer: layer, WorkItem: wi.ID, Summary: rehearsalSummary(layer, rehearsal),
		Data: map[string]any{"role": rehearsal.Role, "calls": rehearsal.Calls,
			"refusals": refusalTexts(rehearsal), "unchecked": rehearsal.Unchecked,
			"error": rehearsal.Error}})
	return &rehearsal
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
			Action: string(resource.Action)})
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
	if rehearsal.Error != "" {
		fmt.Fprintf(log, "permissions: not rehearsed in full: %s\n", rehearsal.Error)
	}
}

// permissionWarnings returns the warnings of the rehearsals of the current plans of a work
// item. When the plans cannot be read, the one warning says so.
func (o *Orchestrator) permissionWarnings(workItem string) []string {
	plans, err := o.Plans(workItem, false)
	if err != nil {
		return []string{"The core could not read the rehearsals of the plans: " + err.Error()}
	}
	return rehearsalWarnings(plans)
}

// rehearsalWarnings returns the warnings of the rehearsals of the plans for the approver:
// each call that IAM would refuse, and each rehearsal that did not run in full.
func rehearsalWarnings(plans []Plan) []string {
	warnings := []string{}
	for _, plan := range plans {
		rehearsal := plan.Rehearsal
		if rehearsal == nil {
			continue
		}
		for _, refusal := range rehearsal.Refusals {
			warnings = append(warnings, fmt.Sprintf("Layer %s: %s", plan.Layer, refusal.Text))
		}
		if rehearsal.Error != "" {
			warnings = append(warnings, fmt.Sprintf("Layer %s: the permissions of the apply "+
				"were not rehearsed in full: %s", plan.Layer, rehearsal.Error))
		}
	}
	return warnings
}
