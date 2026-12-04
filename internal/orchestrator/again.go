package orchestrator

import (
	"errors"
	"fmt"
	"slices"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// activeStates are the states of a work item that moves on by itself or waits for a
// decision. A work item in another state has stopped: it ended, or it waits for a change
// that nothing in the core makes (ChangesRequested).
var activeStates = []string{StateDetected, StateDrafting, StatePlanned, StateAwaitingApproval,
	StateApproved, StateScheduled, StateApplying, StateVerifying}

// Active reports whether a work item in this state is in progress or waits for a decision.
func Active(state string) bool { return slices.Contains(activeStates, state) }

// againStates are the states from which a person can run a work item again.
var againStates = []string{StateFailed, StateChangesRequested}

// openWork returns an active work item of the environment that changes one of the layers,
// and the first layer that they share. found is false when there is none.
func (o *Orchestrator) openWork(env string, layers []string) (other WorkItem, layer string,
	found bool, err error) {
	items, err := o.List()
	if err != nil {
		return WorkItem{}, "", false, err
	}
	other, layer, found = OpenWorkIn(items, env, layers)
	return other, layer, found, nil
}

// OpenWorkIn returns the active work item among items that belongs to the environment and
// changes one of the layers, and the first layer that they share. found is false when
// there is none. Such a work item blocks new work on those layers.
func OpenWorkIn(items []WorkItem, env string, layers []string) (other WorkItem, layer string,
	found bool) {
	for _, wi := range items {
		if wi.Env != env || !Active(wi.State) {
			continue
		}
		for _, layer := range wi.Layers {
			if slices.Contains(layers, layer) {
				return wi, layer, true
			}
		}
	}
	return WorkItem{}, "", false
}

// StartBlocker says why a first deployment of the environment cannot start now, or is
// empty when it can: the environment has no runner, so its plans would fail; an active work
// item changes one of its layers, as StartWork refuses; or the layer of the application is
// applied already, so a new plan would change nothing.
func (o *Orchestrator) StartBlocker(env string, items []WorkItem) (string, error) {
	if reason := o.Envs[env].NoRunner; reason != "" {
		return reason, nil
	}
	deployed, err := o.deployed(env)
	if err != nil || deployed != "" {
		return deployed, err
	}
	if other, layer, found := OpenWorkIn(items, env, o.Envs[env].BlankSlateLayers()); found {
		return busy(other, layer), nil
	}
	return "", nil
}

// deployed says that the layer of the application of the environment is applied, or is
// empty when it is not. A first deployment of such an environment would change nothing.
func (o *Orchestrator) deployed(env string) (string, error) {
	outputs, err := store.LayerOutputs(o.DB, env, o.App.Layer)
	if err != nil || len(outputs) == 0 {
		return "", err
	}
	return fmt.Sprintf("layer %s of %s is applied", o.App.Layer, env), nil
}

// busy says that an open work item changes a layer, so new work on that layer must wait.
func busy(other WorkItem, layer string) string {
	return fmt.Sprintf("%s is open (state %s) and changes layer %s of %s. Wait until it ends",
		other.ID, other.State, layer, other.Env)
}

// StartWork creates a work item, unless an active work item of the same environment
// changes one of its layers. The refusal wraps ErrConflict and names that work item.
func (o *Orchestrator) StartWork(n NewWorkItem) (WorkItem, error) {
	o.startMu.Lock()
	defer o.startMu.Unlock()
	other, layer, found, err := o.openWork(n.Env, n.Layers)
	if err != nil {
		return WorkItem{}, err
	}
	if found {
		return WorkItem{}, fmt.Errorf("%w: %s", ErrConflict, busy(other, layer))
	}
	return o.Create(n)
}

// ActionCheck says whether a person can take an action on a work item now: run it again
// (CheckRunAgain) or verify it again (CheckVerifyAgain).
type ActionCheck struct {
	// Possible is true when the action can start now.
	Possible bool `json:"possible"`
	// Reason says why it is not possible. It is empty when it is possible.
	Reason string `json:"reason,omitempty"`
	// Blocker is the work item that stands in the way: an open work item that changes the
	// same layers, the work item that already runs this one again, or later work that
	// applied one of its layers.
	Blocker string `json:"blocker,omitempty"`
	// cause is the error that the action wraps: ErrInvalid or ErrConflict.
	cause error
}

func cannot(cause error, blocker, format string, args ...any) ActionCheck {
	return ActionCheck{Reason: fmt.Sprintf(format, args...), Blocker: blocker, cause: cause}
}

// possible is the result of a check that finds no reason against the action.
var possible = ActionCheck{Possible: true}

// CheckRunAgain says whether a person can run the work item again now. A work item can run
// again when it changes layers, failed or has changes requested, and was not run again
// already. It cannot run again while another work item of its environment that changes one
// of its layers is open, when its pull request is no longer open, or when it failed after
// every layer was applied: a new plan would change nothing, so the verification would not
// run again. The error is for a failure to read the records.
func (o *Orchestrator) CheckRunAgain(wi WorkItem) (ActionCheck, error) {
	if _, _, isRunbook := RunbookOf(wi); isRunbook {
		return firstRefusal(wi, o.checkRunbookRun, o.checkFollowed)
	}
	return firstRefusal(wi, checkStopped, o.checkFollowed, o.checkVerified, o.checkDeployed,
		o.checkPull, o.checkOpenWork)
}

// firstRefusal runs the checks in order and returns the first one that refuses, or possible.
func firstRefusal(wi WorkItem, checks ...func(WorkItem) (ActionCheck, error)) (ActionCheck,
	error) {
	for _, check := range checks {
		result, err := check(wi)
		if err != nil || !result.Possible {
			return result, err
		}
	}
	return possible, nil
}

// checkDeployed refuses a blank slate of an environment that another work item deployed
// since: a new plan would change nothing.
func (o *Orchestrator) checkDeployed(wi WorkItem) (ActionCheck, error) {
	if wi.Kind != KindBlankSlate {
		return possible, nil
	}
	deployed, err := o.deployed(wi.Env)
	if err != nil || deployed == "" {
		return possible, err
	}
	return cannot(ErrConflict, "", "%s, so a first deployment would change nothing", deployed),
		nil
}

// checkStopped refuses a work item that changes no layer, or that did not stop.
func checkStopped(wi WorkItem) (ActionCheck, error) {
	if len(wi.Layers) == 0 {
		return cannot(ErrInvalid, "", "%s is a work item of kind %s and changes no layer. "+
			"Only a deployment of layers runs again", wi.ID, wi.Kind), nil
	}
	if !slices.Contains(againStates, wi.State) {
		return cannot(ErrConflict, "", "%s is in state %s. Only a work item that failed or "+
			"that has changes requested runs again", wi.ID, wi.State), nil
	}
	return possible, nil
}

// checkFollowed refuses a work item that already runs again as another one.
func (o *Orchestrator) checkFollowed(wi WorkItem) (ActionCheck, error) {
	links, err := o.Links(wi.ID)
	if err != nil || links.RetriedBy == "" {
		return possible, err
	}
	return cannot(ErrConflict, links.RetriedBy, "%s already runs again as %s", wi.ID,
		links.RetriedBy), nil
}

// checkVerified refuses a work item that failed during its verification, and points to
// Verify again when it is possible.
func (o *Orchestrator) checkVerified(wi WorkItem) (ActionCheck, error) {
	outcome, err := o.Outcome(wi)
	if err != nil || outcome.From != StateVerifying {
		return possible, err
	}
	verify, err := o.CheckVerifyAgain(wi)
	if err != nil {
		return ActionCheck{}, err
	}
	next := "Find the cause with a debug session"
	if verify.Possible {
		next = "Use Verify again to check it without a plan or an apply, or find the cause " +
			"with a debug session"
	}
	return cannot(ErrConflict, "", "every layer of %s was applied, and it failed during the "+
		"verification. A new plan would change nothing, so the verification would not run "+
		"again. %s", wi.ID, next), nil
}

// checkPull refuses a work item whose pull request is no longer open.
func (o *Orchestrator) checkPull(wi WorkItem) (ActionCheck, error) {
	if wi.PRID == 0 {
		return possible, nil
	}
	pr, err := o.Forge.Pull(wi.PRID)
	if err != nil || pr.State == "open" {
		return possible, err
	}
	return cannot(ErrConflict, "", "pull request #%d of %s is %s, so %s cannot run again. "+
		"Open a new pull request for the change", pr.ID, wi.ID, pr.State, wi.ID), nil
}

// checkOpenWork refuses a work item while an open work item changes one of its layers.
func (o *Orchestrator) checkOpenWork(wi WorkItem) (ActionCheck, error) {
	other, layer, found, err := o.openWork(wi.Env, wi.Layers)
	if err != nil || !found {
		return possible, err
	}
	return cannot(ErrConflict, other.ID, "%s", busy(other, layer)), nil
}

// RunAgain creates a new work item that runs a stopped work item again: the same kind,
// environment, title and layers, and the same pull request when it has one, brought up to
// date with main first. The new work item names the old one in RetryOf, and the audit log
// of the old one records the new one. The old work item does not change: it stays a closed
// record. The caller plans the new work item with PlanWorkItem. Its plans are new, so it
// waits for new approvals: an approval covers the plans of one work item only.
//
// A refusal wraps ErrInvalid or ErrConflict and says why. When the pull request cannot be
// attached, the new work item fails with the reason, and RunAgain returns it with no
// error: the failure is a record of the new work item.
func (o *Orchestrator) RunAgain(id string, actor User) (WorkItem, error) {
	o.startMu.Lock()
	defer o.startMu.Unlock()
	old, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	check, err := o.CheckRunAgain(old)
	if err != nil {
		return WorkItem{}, err
	}
	if !check.Possible {
		return WorkItem{}, fmt.Errorf("%w: %s", check.cause, check.Reason)
	}
	if _, _, isRunbook := RunbookOf(old); isRunbook {
		return o.runbookAgain(old, actor)
	}
	wi, err := o.Create(NewWorkItem{Title: old.Title, Kind: old.Kind, Env: old.Env,
		Layers: old.Layers, Packs: old.Packs, Actor: actor.Name, RetryOf: old.ID,
		Trigger: fmt.Sprintf("Run again of %s by %s", old.ID, actor.Display)})
	if err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "workitem.run_again", Actor: actor.Name, Env: old.Env,
		WorkItem: old.ID, Summary: fmt.Sprintf("%s runs again as %s", old.ID, wi.ID),
		Data: map[string]any{"run_again_as": wi.ID, "state": old.State}})
	return o.carryOver(wi, old, actor.Name)
}

// carryOver gives a work item that runs again what it needs of the old one: the work item
// that a rollback rolls back, so that its verification does not start another rollback,
// and the pull request, which it then attaches. The new work item holds the pull request
// before the attach, so that a failed attach leaves a work item that runs again with it.
func (o *Orchestrator) carryOver(wi, old WorkItem, actor string) (WorkItem, error) {
	if old.RollbackOf == "" && old.PRID == 0 {
		return wi, nil
	}
	wi.RollbackOf, wi.PRID = old.RollbackOf, old.PRID
	if err := o.save(wi); err != nil {
		return WorkItem{}, err
	}
	if old.PRID == 0 {
		return wi, nil
	}
	return o.attachAgain(wi, old.PRID, actor)
}

// attachAgain brings the pull request of a work item that runs again up to date with main
// and attaches it to the new work item. When it cannot, the new work item fails with the
// reason, and attachAgain returns it with no error.
func (o *Orchestrator) attachAgain(wi WorkItem, prID int64, actor string) (WorkItem, error) {
	if _, err := o.Forge.SyncPull(prID); err != nil {
		reason := fmt.Sprintf("bring pull request #%d up to date with main: %v", prID, err)
		return wi, o.setState(&wi, StateFailed, "forge", reason)
	}
	attached, err := o.AttachPull(wi.ID, prID, actor)
	if err != nil {
		return o.Get(wi.ID)
	}
	return attached, nil
}

// fail moves a work item to Failed with the error as the reason and the actor as the one
// that failed it. It returns the error.
func (o *Orchestrator) fail(wi *WorkItem, actor string, cause error) error {
	if err := o.setState(wi, StateFailed, actor, cause.Error()); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// Links are the work items that follow a work item.
type Links struct {
	// RetriedBy is the work item that runs this one again.
	RetriedBy string `json:"retried_by"`
	// RolledBackBy is the first work item that rolls this one back.
	RolledBackBy string `json:"rolled_back_by"`
	// SupersededBy is the later work item that superseded this one (see StateSuperseded), so
	// that it needs no attention.
	SupersededBy string `json:"superseded_by"`
}

// Links returns the work items that follow a work item.
func (o *Orchestrator) Links(id string) (Links, error) {
	links, err := o.followers(id)
	if err != nil {
		return Links{}, err
	}
	superseded, err := o.Audit.Query(audit.Filter{WorkItem: id,
		Types: []string{"workitem.superseded"}, Descending: true, Limit: 1})
	if err != nil {
		return Links{}, err
	}
	if len(superseded) > 0 {
		links.SupersededBy, _ = superseded[0].Data["superseded_by"].(string)
	}
	return links, nil
}

// followers returns the work items that run a work item again or roll it back.
func (o *Orchestrator) followers(id string) (Links, error) {
	rows, err := o.DB.Query(`SELECT id, retry_of FROM work_items
		WHERE retry_of = $1 OR rollback_of = $1 ORDER BY created_at, id`, id)
	if err != nil {
		return Links{}, fmt.Errorf("find the work items that follow %s: %w", id, err)
	}
	defer rows.Close()
	var links Links
	for rows.Next() {
		var next, retryOf string
		if err := rows.Scan(&next, &retryOf); err != nil {
			return Links{}, fmt.Errorf("scan a work item that follows %s: %w", id, err)
		}
		switch {
		case retryOf == id && links.RetriedBy == "":
			links.RetriedBy = next
		case retryOf != id && links.RolledBackBy == "":
			links.RolledBackBy = next
		}
	}
	return links, rows.Err()
}

// Outcome is the last change of state of a work item: who or what made it, and why. For a
// work item that failed, By is the one that failed it.
type Outcome struct {
	State  string `json:"state"`
	From   string `json:"from"`
	By     string `json:"by"`
	Reason string `json:"reason"`
	At     string `json:"at"`
	// seq is the place of the change in the audit log, or 0 when there was none.
	seq int64
}

// Outcome returns the last change of state of a work item, from the audit log. A work item
// that never changed state has its state and the time it was created.
func (o *Orchestrator) Outcome(wi WorkItem) (Outcome, error) {
	events, err := o.Audit.Query(audit.Filter{WorkItem: wi.ID,
		Types: []string{"workitem.state_changed"}, Descending: true, Limit: 1})
	if err != nil {
		return Outcome{}, err
	}
	if len(events) == 0 {
		return Outcome{State: wi.State, At: wi.CreatedAt}, nil
	}
	last := events[0]
	from, _ := last.Data["from"].(string)
	to, _ := last.Data["to"].(string)
	reason, _ := last.Data["reason"].(string)
	return Outcome{State: to, From: from, By: last.Actor, Reason: reason, At: last.TS,
		seq: last.Seq}, nil
}
