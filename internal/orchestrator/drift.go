package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// The work items of drift (docs/PLAN.md section 5.8). A drift check plans the layers at the
// head of main; its plan reconciles. Keep this change and Delegate open a pull request on
// the rules of drift of the environment, platform/drift/<env>.json.
const (
	KindDrift         = "drift"
	KindDriftKeep     = "drift-keep"
	KindDriftDelegate = "drift-delegate"
)

// RulesLayers are the layers that read the rules of drift: their Kubernetes provider
// ignores the delegated keys, and 40-platform keeps the kept labels and skips the delegated
// Secrets.
var RulesLayers = []string{"30-data", pack.TargetsLayer}

// Rules returns the rules of drift of an environment at a ref of the platform repository.
// No file means no rules, and so does a forge that has no platform repository yet: the core
// seeds it at its first start.
func (o *Orchestrator) Rules(env, ref string) (drift.Rules, error) {
	if !o.Forge.Exists(PlatformRepo) {
		return drift.Rules{}, nil
	}
	text, err := o.Forge.ReadFile(PlatformRepo, ref, drift.Path(env))
	if errors.Is(err, forge.ErrFileNotFound) {
		return drift.Rules{}, nil
	}
	if err != nil {
		return drift.Rules{}, fmt.Errorf("read %s at %s: %w", drift.Path(env), ref, err)
	}
	return drift.Parse([]byte(text))
}

// RulesOrNone returns the rules of drift of an environment on main for a reader that must
// go on when they are not valid, such as the start of the core: then they count as none,
// and the log says why. A pull request that changes them must mend them first.
func (o *Orchestrator) RulesOrNone(env string) (drift.Rules, error) {
	rules, err := o.Rules(env, "main")
	if errors.Is(err, drift.ErrInvalid) {
		slog.Warn("the rules of drift on main are not valid, so they count as none",
			"env", env, "file", drift.Path(env), "error", err)
		return drift.Rules{}, nil
	}
	return rules, err
}

// editableRules returns the rules of drift on main for an action that changes them. Rules
// that are not valid are refused with ErrInvalid: mend them in a pull request first.
func (o *Orchestrator) editableRules(env string) (drift.Rules, error) {
	rules, err := o.Rules(env, "main")
	if errors.Is(err, drift.ErrInvalid) {
		return drift.Rules{}, fmt.Errorf("%w: %v; mend %s in a pull request first", ErrInvalid,
			err, drift.Path(env))
	}
	return rules, err
}

// rulesChange returns what the pull request of a work item changes in the rules of drift
// of its environment. It refuses rules at the head that are not valid, and an added entry
// that does not name the work item or a work item that it runs again.
func (o *Orchestrator) rulesChange(wi WorkItem) (drift.Change, error) {
	if wi.PRID == 0 || wi.BaseCommit == "" || wi.BaseCommit == wi.Commit {
		return drift.Change{}, nil
	}
	head, err := o.Rules(wi.Env, wi.Commit)
	if err != nil {
		return drift.Change{}, fmt.Errorf("the pull request changes %s: %w",
			drift.Path(wi.Env), err)
	}
	base, err := o.baseRules(wi)
	if err != nil {
		return drift.Change{}, err
	}
	chain, err := o.retryChain(wi)
	if err != nil {
		return drift.Change{}, err
	}
	change := drift.Compare(base, head)
	if err := change.CheckAdded(chain...); err != nil {
		return drift.Change{}, fmt.Errorf("the pull request changes %s: %w",
			drift.Path(wi.Env), err)
	}
	return change, nil
}

// baseRules returns the rules at the base of the pull request of a work item. Rules that
// are not valid count as none, so that a pull request can mend them.
func (o *Orchestrator) baseRules(wi WorkItem) (drift.Rules, error) {
	base, err := o.Rules(wi.Env, wi.BaseCommit)
	if errors.Is(err, drift.ErrInvalid) {
		return drift.Rules{}, nil
	}
	return base, err
}

// retryChain returns the work item and each work item that it runs again, the newest
// first: a pull request that runs again keeps the entries that name the first work item.
func (o *Orchestrator) retryChain(wi WorkItem) ([]string, error) {
	chain := []string{wi.ID}
	for wi.RetryOf != "" && !slices.Contains(chain, wi.RetryOf) {
		chain = append(chain, wi.RetryOf)
		var err error
		if wi, err = o.Get(wi.RetryOf); err != nil {
			return nil, err
		}
	}
	return chain, nil
}

// inspection sets the reads of a plan job of a drift check: the metadata of the objects of
// the layer and, in 40-platform, of the Secrets that another owner supplies. Rules that are
// not valid add no Secret to read; the plan still runs, and the drift report says that it
// could not read the rules.
func (o *Orchestrator) inspection(wi WorkItem, layer string, spec *jobspec.Job) error {
	if wi.Kind != KindDrift {
		return nil
	}
	spec.Inspect = true
	if layer != pack.TargetsLayer {
		return nil
	}
	rules, err := o.Rules(wi.Env, wi.Commit)
	if errors.Is(err, drift.ErrInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	spec.InspectMore = rules.SecretsToRead()
	return nil
}

// objectsKey is the key of the objects that the plan job of a plan read.
func objectsKey(planID int64) string {
	return "drift.objects." + strconv.FormatInt(planID, 10)
}

// storeObjects keeps the objects that the job of a plan of a drift check read.
func (o *Orchestrator) storeObjects(plan Plan, result jobspec.Result) error {
	if !result.Inspected {
		return nil
	}
	objects := result.Objects
	if objects == nil {
		objects = []jobspec.Object{}
	}
	text, err := json.Marshal(objects)
	if err != nil {
		return fmt.Errorf("encode the objects of plan %d: %w", plan.ID, err)
	}
	return store.SetKV(o.DB, objectsKey(plan.ID), string(text))
}

// PlanObjects returns the objects that the job of a plan of a drift check read, and false
// when the job read none: the runner of an older release does not read them.
func (o *Orchestrator) PlanObjects(planID int64) ([]jobspec.Object, bool, error) {
	text, err := store.GetKV(o.DB, objectsKey(planID))
	if err != nil || text == "" {
		return nil, false, err
	}
	var objects []jobspec.Object
	if err := json.Unmarshal([]byte(text), &objects); err != nil {
		return nil, false, fmt.Errorf("decode the objects of plan %d: %w", planID, err)
	}
	return objects, true, nil
}

// reportKey is the key of the drift report of a drift check.
func reportKey(workItem string) string { return "drift.report." + workItem }

// SaveDriftReport keeps the report of a drift check.
func (o *Orchestrator) SaveDriftReport(report drift.Report) error {
	text, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode the drift report of %s: %w", report.WorkItem, err)
	}
	return store.SetKV(o.DB, reportKey(report.WorkItem), string(text))
}

// DriftReport returns the report of a drift check, and false when the work item has none.
func (o *Orchestrator) DriftReport(workItem string) (drift.Report, bool, error) {
	text, err := store.GetKV(o.DB, reportKey(workItem))
	if err != nil || text == "" {
		return drift.Report{}, false, err
	}
	var report drift.Report
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		return drift.Report{}, false, fmt.Errorf("decode the drift report of %s: %w",
			workItem, err)
	}
	return report, true, nil
}

// rulesMerged records a change of the rules of drift after its pull request merged: what it
// added and who approved it.
func (o *Orchestrator) rulesMerged(wi WorkItem, approvers []string) error {
	change, err := o.rulesChange(wi)
	if err != nil || !change.Changed() {
		return err
	}
	o.emit(audit.Event{Type: "drift.rules_changed", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("The rules of drift of %s changed: %s",
			wi.Env, wi.Title),
		Data: map[string]any{"keep": change.Keep, "delegate": change.Delegate,
			"added": change.Added, "approvers": approvers, "file": drift.Path(wi.Env)}})
	return o.supersedeDriftChecks(wi)
}

// InputsOwner returns the tool that supplies the Secret <pack>-inputs of a pack in an
// environment, by the rules of drift on main, or "" when the platform makes it from the
// inputs that a person gives.
func (o *Orchestrator) InputsOwner(env, name string) (string, error) {
	rules, err := o.RulesOrNone(env)
	if err != nil {
		return "", err
	}
	owner, found := rules.InputsOwner(name)
	if !found {
		return "", nil
	}
	return owner.Owner, nil
}

// WorkItemApprovers returns the people who approved a work item or a work item that runs it
// again, once each: the approvers of the entry of the rules of drift that the work item
// added. A work item that does not exist has none.
func (o *Orchestrator) WorkItemApprovers(id string) ([]string, error) {
	names, seen := []string{}, []string{}
	for id != "" && !slices.Contains(seen, id) {
		seen = append(seen, id)
		approvals, err := o.Approvals(id)
		if err != nil {
			return nil, err
		}
		for _, a := range approvals {
			if a.Decision == "approve" && !slices.Contains(names, a.Approver) {
				names = append(names, a.Approver)
			}
		}
		links, err := o.followers(id)
		if err != nil {
			return nil, err
		}
		id = links.RetriedBy
	}
	return names, nil
}

// supersedeDriftChecks ends each drift check of the environment that did not start its
// apply, after a change of the rules of drift merged: its plan was made with the old rules,
// so its apply would undo what the new rules keep or delegate. The next check plans again.
func (o *Orchestrator) supersedeDriftChecks(merged WorkItem) error {
	items, err := o.List()
	if err != nil {
		return err
	}
	for _, wi := range items {
		if wi.Kind == KindDrift && wi.Env == merged.Env &&
			slices.Contains(unappliedStates, wi.State) {
			if err := o.supersedeCheck(wi.ID, merged); err != nil {
				return err
			}
		}
	}
	return nil
}

// supersedeCheck marks the plans of a drift check superseded, records workitem.superseded
// and moves it to Superseded. It holds the lock of the decisions on the check.
func (o *Orchestrator) supersedeCheck(id string, merged WorkItem) error {
	unlock := o.lockDecisions(id)
	defer unlock()
	check, err := o.Get(id)
	if err != nil || !slices.Contains(unappliedStates, check.State) {
		return err
	}
	if _, err := o.DB.Exec(`UPDATE plans SET superseded = 1 WHERE work_item = $1`,
		check.ID); err != nil {
		return fmt.Errorf("mark the plans of %s superseded: %w", check.ID, err)
	}
	o.emit(audit.Event{Type: "workitem.superseded", Actor: "orchestrator", Env: check.Env,
		WorkItem: check.ID, Summary: fmt.Sprintf("%s is superseded by %s", check.ID, merged.ID),
		Data: map[string]any{"superseded_by": merged.ID, "state": check.State}})
	check.MaintenanceWindow = ""
	reason := fmt.Sprintf("%s changed the rules of drift after this check planned. Its plan "+
		"could undo what the rules now keep or delegate; the next drift check plans again",
		merged.ID)
	return o.setState(&check, StateSuperseded, "orchestrator", reason)
}
