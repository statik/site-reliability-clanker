package detect

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// driftLayers are the layers that a drift check plans when they are applied.
var driftLayers = []string{"30-data", "40-platform", "50-app"}

// CheckDrift plans every applied layer at the head of main. A plan with changes means that
// the environment differs from the code. The work item of the check becomes the
// reconciliation and waits for approval; without changes it closes as a tier T0 check.
// Each check writes its drift report (internal/drift), also when the plans are clean: the
// report lists what another tool owns. In an environment where only the changes that people
// push run plans (orchestrator.EnvConfig.OnlyPushedChanges), it plans nothing.
func (d *Detector) CheckDrift(ctx context.Context, env string) (orchestrator.WorkItem, error) {
	if config := d.Orch.Envs[env]; config.OnlyPushedChanges() {
		return orchestrator.WorkItem{}, fmt.Errorf("drift check of %s: only the changes that "+
			"people push run plans on %s for now, so the control plane runs no nightly drift "+
			"check there (#388)", env, config.Cloud)
	}
	wi, err := d.NewDriftCheck(env, "detector:drift", "Nightly plan of every layer "+
		"against the code on main")
	if err != nil {
		return orchestrator.WorkItem{}, err
	}
	return d.RunDriftCheck(ctx, wi)
}

// NewDriftCheck creates the work item of a drift check of the applied layers of env.
func (d *Detector) NewDriftCheck(env, actor, trigger string) (orchestrator.WorkItem, error) {
	layers := []string{}
	for _, layer := range driftLayers {
		if d.runningLayer(env, layer) {
			layers = append(layers, layer)
		}
	}
	if len(layers) == 0 {
		return orchestrator.WorkItem{}, fmt.Errorf("drift check of %s: no layer is applied", env)
	}
	return d.Orch.Create(orchestrator.NewWorkItem{Title: "Drift check and reconciliation",
		Kind: orchestrator.KindDrift, Env: env, Layers: layers, Actor: actor, Trigger: trigger})
}

// RunDriftCheck plans the work item of a drift check, writes its report and opens the
// finding of a drift that waits for a decision.
func (d *Detector) RunDriftCheck(ctx context.Context, wi orchestrator.WorkItem) (
	orchestrator.WorkItem, error) {
	wi, err := d.Orch.PlanWorkItem(ctx, wi.ID)
	if err != nil {
		return wi, err
	}
	report, err := d.driftReport(wi)
	if err != nil {
		return wi, err
	}
	if err := d.Orch.SaveDriftReport(report); err != nil {
		return wi, err
	}
	d.Audit.MustAppend(audit.Event{Type: "drift.checked", Actor: "detector:drift",
		Env: wi.Env, WorkItem: wi.ID, Summary: checkedSummary(report),
		Data: map[string]any{"unexpected": len(report.Unexpected),
			"delegated": len(report.Delegated), "owners": owners(report),
			"notes": report.Notes}})
	if wi.State != orchestrator.StateAwaitingApproval {
		return wi, nil
	}
	key := fmt.Sprintf("drift:%s:%s", wi.Env, wi.ID)
	err = d.open(ctx, Finding{Detector: "drift", Env: wi.Env, Key: key,
		Title: fmt.Sprintf("Drift in %s: %s differs from the code", wi.Env,
			strings.Join(driftedObjects(report), ", ")),
		Detail: map[string]any{"kind": "drift", "resources": driftedObjects(report),
			"work_item": wi.ID, "unexpected": len(report.Unexpected),
			"delegated": len(report.Delegated)}})
	if err != nil {
		return wi, err
	}
	return wi, d.SetWorkItem(key, wi.ID, "drafted")
}

// driftReport classifies the plans of a drift check with the rules of drift at its commit.
func (d *Detector) driftReport(wi orchestrator.WorkItem) (drift.Report, error) {
	notes := []string{}
	rules, err := d.Orch.Rules(wi.Env, wi.Commit)
	if err != nil {
		notes = append(notes, fmt.Sprintf("the rules of drift were not read, so the report "+
			"names no owner: %v", err))
		rules = drift.Rules{}
	}
	plans, err := d.Orch.Plans(wi.ID, false)
	if err != nil {
		return drift.Report{}, err
	}
	layers := []drift.LayerPlan{}
	for _, p := range plans {
		planJSON, err := d.Orch.PlanJSON(p.ID)
		if err != nil {
			return drift.Report{}, err
		}
		objects, inspected, err := d.Orch.PlanObjects(p.ID)
		if err != nil {
			return drift.Report{}, err
		}
		if !inspected {
			notes = append(notes, fmt.Sprintf("%s: the runner read no field managers and no "+
				"delegated keys", p.Layer))
		}
		layers = append(layers, drift.LayerPlan{Layer: p.Layer, PlanJSON: planJSON,
			Facts: p.Facts, Objects: objects})
	}
	report, err := drift.Classify(rules, layers)
	if err != nil {
		return drift.Report{}, err
	}
	report.Env, report.WorkItem, report.Commit = wi.Env, wi.ID, wi.Commit
	report.Notes = append(notes, report.Notes...)
	return report, nil
}

// driftedObjects names each object or output with a difference, once.
func driftedObjects(report drift.Report) []string {
	names := []string{}
	for _, d := range report.Unexpected {
		name := d.Address
		switch {
		case d.Field == drift.FieldOutput:
			name = d.Layer + " output " + d.Key
		case d.Name != "" && d.Namespace != "":
			name = d.Kind + " " + d.Namespace + "/" + d.Name
		case d.Name != "":
			name = d.Kind + " " + d.Name
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// owners returns the owners of the delegated keys and Secrets of a report, once each.
func owners(report drift.Report) []string {
	names := []string{}
	for _, d := range report.Delegated {
		if !slices.Contains(names, d.Owner) {
			names = append(names, d.Owner)
		}
	}
	return names
}

func checkedSummary(report drift.Report) string {
	text := fmt.Sprintf("Drift check of %s: %d differences from the code", report.Env,
		len(report.Unexpected))
	if len(report.Delegated) > 0 {
		text += fmt.Sprintf("; %d keys or Secrets owned by %s", len(report.Delegated),
			strings.Join(owners(report), ", "))
	}
	return text
}
