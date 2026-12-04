package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// KindPackInputs is the kind of the work item that applies new inputs of packs, such as a
// renewed licence (docs/PACKS.md D.4): 40-platform writes them into the Secret
// <name>-inputs, the incident runbook of each pack restarts the component that reads them
// when it starts, and the application layer applies what is left of the packs, such as a
// first install that failed without a valid licence. Then the verification checks them.
const KindPackInputs = "pack-inputs"

// inputsOutput is the output of 40-platform with the revision of the inputs of each pack
// that its last apply wrote.
const inputsOutput = "pack_inputs_revision"

// ApplyNewInputs opens the work item that applies the inputs of the installed packs of the
// environment whose revision in the settings of the core (InputRevisions) is not the one
// that the last apply of 40-platform wrote, and of the host packs whose revision in the
// database is not the one that the last apply of 50-app brought to their hosts. It plans
// like any other work item and needs the approvals of its tier; a work item of host packs
// only plans 50-app. found is false when no input changed, when the layer has no output of
// the revisions yet (it was never applied, or before the output), or when an open work item
// changes one of its layers: its apply writes the new inputs too, or ends first. The core
// calls it at each start, after it read its settings, when a person gives inputs to a host
// pack, and when a work item on these layers ends.
func (o *Orchestrator) ApplyNewInputs(env string) (wi WorkItem, found bool, err error) {
	return o.applyNewInputs(env, nil)
}

// applyNewInputs is ApplyNewInputs for the inputs that a person gave through the MCP server
// when via is set: the work item records it.
func (o *Orchestrator) applyNewInputs(env string, via *RequestedVia) (wi WorkItem, found bool,
	err error) {
	changed, hasOutput, err := o.changedInputs(env)
	if err != nil {
		return WorkItem{}, false, err
	}
	if !hasOutput {
		changed = nil
	}
	hosts, err := o.changedHostInputs(env)
	if err != nil || len(changed)+len(hosts) == 0 {
		return WorkItem{}, false, err
	}
	layers := []string{AppLayer}
	if len(changed) > 0 {
		layers = []string{pack.TargetsLayer, AppLayer}
	}
	titles, names := []string{}, []string{}
	for _, p := range append(changed, hosts...) {
		titles, names = append(titles, p.Title), append(names, p.Name)
	}
	wi, err = o.StartWork(NewWorkItem{
		Title: "Apply the new inputs of " + strings.Join(titles, " and "), Kind: KindPackInputs,
		Env: env, Layers: layers, Packs: names, Actor: "orchestrator", RequestedVia: via,
		Trigger: fmt.Sprintf("The inputs of %s changed since the last apply of %s",
			strings.Join(titles, " and "), layers[0])})
	if errors.Is(err, ErrConflict) {
		return WorkItem{}, false, nil
	}
	return wi, err == nil, err
}

// applyNewInputsAfter opens and plans the work item that brings the new inputs of host packs
// to their hosts after a work item on 50-app ended, such as an update of the platform code
// that was planned before a person gave a licence. A work item of new inputs opens a new
// one only when it applied 50-app: one that ended without an apply, or failed, would open
// the same work item again; Run again runs it again. The inputs of the packs on Kubernetes
// keep their trigger at the start of the core (docs/PACKS.md D.4).
func (o *Orchestrator) applyNewInputsAfter(ctx context.Context, ended WorkItem) {
	if !slices.Contains(ended.Layers, AppLayer) {
		return
	}
	wi, found, err := o.newHostInputsAfter(ended)
	if err != nil {
		o.emit(audit.Event{Type: "inputs.compare_failed", Actor: "orchestrator",
			Env: ended.Env, WorkItem: ended.ID, Summary: "The core could not compare the " +
				"inputs of the host packs with the last apply: " + err.Error()})
		return
	}
	if found {
		o.planInBackground(ctx, wi)
	}
}

// newHostInputsAfter opens the work item of new inputs after the end of a work item, when
// a host pack has inputs that the last apply of 50-app did not bring.
func (o *Orchestrator) newHostInputsAfter(ended WorkItem) (WorkItem, bool, error) {
	if ended.Kind == KindPackInputs {
		var applies int
		if err := o.DB.QueryRow(`SELECT COUNT(*) FROM jobs WHERE work_item = $1 AND
			layer = $2 AND kind = 'apply' AND status = 'succeeded'`, ended.ID,
			AppLayer).Scan(&applies); err != nil || applies == 0 {
			return WorkItem{}, false, err
		}
	}
	hosts, err := o.changedHostInputs(ended.Env)
	if err != nil || len(hosts) == 0 {
		return WorkItem{}, false, err
	}
	return o.ApplyNewInputs(ended.Env)
}

// changedInputs returns the installed packs of the environment whose inputs have another
// revision than the one that the last apply of 40-platform wrote. hasOutput is false when
// the layer has no output of the revisions: then each installed pack with inputs counts as
// changed.
func (o *Orchestrator) changedInputs(env string) (changed []pack.Pack, hasOutput bool,
	err error) {
	outputs, err := store.LayerOutputs(o.DB, env, pack.TargetsLayer)
	if err != nil {
		return nil, false, err
	}
	applied, hasOutput := outputs[inputsOutput].(map[string]any)
	installed, err := o.InstalledPacks(env)
	if err != nil {
		return nil, false, err
	}
	rules, err := o.RulesOrNone(env)
	if err != nil {
		return nil, false, err
	}
	changed = []pack.Pack{}
	for _, row := range installed {
		if p, differs := o.inputsDiffer(row.Name, applied, rules); differs {
			changed = append(changed, p)
		}
	}
	return changed, hasOutput, nil
}

// inputsDiffer returns the pack of the catalog with the name and whether its inputs in the
// settings of the core differ from the revision that the last apply wrote. A pack with no
// inputs, and one whose Secret another tool supplies, never differs: the layer writes no
// inputs of it.
func (o *Orchestrator) inputsDiffer(name string, applied map[string]any,
	rules drift.Rules) (pack.Pack, bool) {
	entry, inCatalog := o.Catalog[name]
	revision := o.InputRevisions[name]
	_, supplied := rules.InputsOwner(name)
	if !inCatalog || revision == 0 || supplied {
		return pack.Pack{}, false
	}
	was, _ := applied[name].(float64)
	return entry.Pack, uint32(was) != revision
}

// afterLayer runs what follows the apply of one layer of a work item: after 40-platform
// of new inputs, the restart of the components that read them, before the next layer; then
// the hook LayerApplied.
func (o *Orchestrator) afterLayer(ctx context.Context, wi WorkItem, layer string) error {
	if wi.Kind == KindPackInputs && layer == pack.TargetsLayer {
		o.restartForInputs(ctx, wi)
	}
	if o.Hooks.LayerApplied == nil {
		return nil
	}
	return o.Hooks.LayerApplied(ctx, wi, layer)
}

// restartForInputs runs the incident runbook of each pack of a work item of new inputs after
// its apply of 40-platform and before its apply of the application layer, such as
// restart-component of Posit Connect, which reads its licence only when it starts. A run
// under a standing approval runs now, so the application layer and the verification meet
// the restarted application. A run without one waits for a decision, and the work item goes
// on before it. A pack without an incident runbook gets no restart. Nor does a host pack:
// 40-platform does not bring its inputs to its host, and the step licence of the
// application layer applies them and starts the application again (docs/PACKS.md E.12).
func (o *Orchestrator) restartForInputs(ctx context.Context, wi WorkItem) {
	for _, name := range wi.Packs {
		p := o.Catalog[name].Pack
		if p.IsHost() || p.Incident == nil || p.Incident.Runbook == "" {
			continue
		}
		req := RunbookRequest{Env: wi.Env, Pack: name, Name: p.Incident.Runbook,
			Params: map[string]string{"component": p.Incident.Component}, Actor: "orchestrator",
			Trigger: fmt.Sprintf("%s applied new inputs of %s, which it reads when it starts",
				wi.ID, p.Title),
			Title: fmt.Sprintf("Restart %s of %s to read its new inputs", p.Incident.Component,
				p.Title)}
		if err := o.startRestart(ctx, req); err != nil {
			o.emit(audit.Event{Type: "inputs.restart_failed", Actor: "orchestrator",
				Env: wi.Env, WorkItem: wi.ID, Summary: fmt.Sprintf("The restart of %s after "+
					"its new inputs failed: %v", p.Title, err),
				Data: map[string]any{"pack": name, "runbook": p.Incident.Runbook}})
		}
	}
}

// startRestart runs a restart under its standing approval and waits for its end, or leaves
// it to wait for a decision when no standing approval covers it. The apply of the work item
// of the inputs holds the lock of the environment, so the run applies here and not through
// Apply, which takes that lock.
func (o *Orchestrator) startRestart(ctx context.Context, req RunbookRequest) error {
	run, err := o.RequestRunbook(req)
	if err != nil || run.State != StateApproved {
		return err
	}
	run, err = o.applyRunbook(ctx, run)
	if err == nil && run.State != StateDone {
		err = fmt.Errorf("the run %s ended %s", run.ID, run.State)
	}
	return err
}

// hostInputsScope returns the addresses that a plan of 50-app of a work item of new inputs
// may change: the step licence of each host pack, and the module of each other pack.
func (o *Orchestrator) hostInputsScope(packs []string) []string {
	prefixes := []string{}
	for _, name := range packs {
		if o.Catalog[name].Pack.IsHost() {
			prefixes = append(prefixes, "module.app_"+name+".terraform_data.licence")
			continue
		}
		prefixes = append(prefixes, "module.app_"+name+".")
	}
	return prefixes
}

// inputsScope returns the addresses that a plan of 40-platform of a work item of new inputs
// may change: the Secret <name>-inputs of each of its packs, and nothing else.
func inputsScope(packs []string) []string {
	prefixes := []string{}
	for _, name := range slices.Sorted(slices.Values(packs)) {
		prefixes = append(prefixes,
			`module.platform.module.pack["`+name+`"].kubernetes_secret_v1.inputs`)
	}
	return prefixes
}
