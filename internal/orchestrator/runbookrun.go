package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/runbook"
)

// runbookKindPrefix starts the kind of the work item of a runbook run:
// runbook:<pack>/<name>.
const runbookKindPrefix = "runbook:"

// RunbookOf returns the pack and the name of the runbook of a work item of kind
// runbook:<pack>/<name>. ok is false for a work item of another kind.
func RunbookOf(wi WorkItem) (packName, name string, ok bool) {
	ref, ok := strings.CutPrefix(wi.Kind, runbookKindPrefix)
	if !ok {
		return "", "", false
	}
	packName, name, _ = strings.Cut(ref, "/")
	return packName, name, true
}

// requestDefinition checks a request against the definition of the runbook at the head of
// main, whatever its tier: the runbook must exist and the parameters must be exactly its
// inputs with permitted values. It returns the definition and that commit.
func (o *Orchestrator) requestDefinition(packName, name string, params map[string]string) (
	runbook.Definition, string, error) {
	head, err := o.Forge.Head(RunbooksRepo, "main")
	if err != nil {
		return runbook.Definition{}, "", fmt.Errorf("find runbooks: %w", err)
	}
	definition, err := o.runbookDefinition(head, packName, name)
	if err != nil {
		return runbook.Definition{}, "", err
	}
	if err := definition.CheckInputs(params); err != nil {
		return runbook.Definition{}, "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return definition, head, nil
}

// standingSignerFor returns who signed the standing approval that covers a run of the
// runbook, or "" when none does: only a runbook of tier T1 can have one.
func (o *Orchestrator) standingSignerFor(definition runbook.Definition) (string, error) {
	if definition.Tier != runbook.StandingTier {
		return "", nil
	}
	return o.StandingApprover(definition.Pack, definition.Name)
}

// RequestRunbook checks a request for a run of a runbook and creates its work item. The
// request is checked before the work item exists: the definition, the inputs, the script,
// the environment and its targets. The work item records runbook.requested with the
// runbook, the parameters and the commit of the runbooks repository.
//
// A runbook with a standing approval, which covers only tier T1, is Approved at once, and
// the caller runs it with Apply. Any other run waits in AwaitingApproval for a decision:
// for the approvers that its tier needs, and for at least one.
func (o *Orchestrator) RequestRunbook(req RunbookRequest) (WorkItem, error) {
	definition, commit, err := o.requestDefinition(req.Pack, req.Name, req.Params)
	if err != nil {
		return WorkItem{}, err
	}
	if _, err := o.runbookJob(req, commit); err != nil {
		return WorkItem{}, err
	}
	signer, err := o.standingSignerFor(definition)
	if err != nil {
		return WorkItem{}, err
	}
	if req.Title == "" {
		req.Title = "Runbook: " + req.Ref()
	}
	wi, err := o.Create(NewWorkItem{Title: req.Title, Kind: runbookKindPrefix + req.Ref(),
		Env: req.Env, Trigger: req.Trigger, Actor: req.Actor, RetryOf: req.RetryOf,
		Packs: []string{req.Pack}, RequestedVia: req.Via})
	if err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "runbook.requested", Actor: req.Actor, Env: req.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("Run of runbook %s requested", req.Ref()),
		Data: map[string]any{"pack": req.Pack, "runbook": req.Name, "params": req.Params,
			"commit": commit, "standing_approver": signer}})
	if req.Incident != "" {
		o.recordIncidentRun(req, wi)
	}
	wi.Tier, wi.Commit = definition.Tier, commit
	if signer != "" {
		wi.TierRule = "standing-approval"
		wi.Summary = fmt.Sprintf("Runs the %s runbook under the standing approval that %s "+
			"signed.", req.Ref(), signer)
		if err := o.save(wi); err != nil {
			return WorkItem{}, err
		}
		return wi, o.setState(&wi, StateApproved, "orchestrator",
			"covered by the standing approval of "+signer)
	}
	return o.requestRunbookDecision(wi, definition, req)
}

// recordIncidentRun records on the incident of a request that a run of a runbook started for
// it, and which run it runs again when it is a run again.
func (o *Orchestrator) recordIncidentRun(req RunbookRequest, run WorkItem) {
	summary := fmt.Sprintf("Runbook %s started as %s", req.Ref(), run.ID)
	data := map[string]any{"pack": req.Pack, "runbook": req.Name, "params": req.Params,
		"run": run.ID}
	if req.RetryOf != "" {
		summary = fmt.Sprintf("Runbook %s runs again as %s, after %s", req.Ref(), run.ID,
			req.RetryOf)
		data["retry_of"] = req.RetryOf
	}
	o.emit(audit.Event{Type: "incident.runbook_started", Actor: req.Actor, Env: req.Env,
		WorkItem: req.Incident, Summary: summary, Data: data})
}

// incidentOfRun returns the incident that a run of a runbook was started for, or "".
func (o *Orchestrator) incidentOfRun(run WorkItem) (string, error) {
	events, err := o.Audit.Query(audit.Filter{Env: run.Env,
		Types: []string{"incident.runbook_started"}, Limit: 100000})
	if err != nil {
		return "", err
	}
	for _, event := range events {
		if event.Data["run"] == run.ID {
			return event.WorkItem, nil
		}
	}
	return "", nil
}

// runbookExplanation is what an approver reads on the page of a run that waits for a
// decision: the runbook, its inputs and the environment.
func runbookExplanation(definition runbook.Definition, req RunbookRequest) Explanation {
	inputs := "no input"
	if len(req.Params) > 0 {
		pairs := []string{}
		for _, name := range slices.Sorted(maps.Keys(req.Params)) {
			pairs = append(pairs, name+"="+req.Params[name])
		}
		inputs = strings.Join(pairs, ", ")
	}
	return Explanation{
		Sentence: fmt.Sprintf("Run the runbook %s of %s on %s with %s.", definition.Name,
			definition.Pack, req.Env, inputs),
		Why: definition.Description,
		Rollback: "A runbook is a reviewed script of the runbooks repository. It runs under " +
			"its own short-lived grant, with the inputs above.",
		Source: "template"}
}

// requestRunbookDecision puts the run of a runbook that no standing approval covers in
// AwaitingApproval, and asks for the approvers that it needs.
func (o *Orchestrator) requestRunbookDecision(wi WorkItem, definition runbook.Definition,
	req RunbookRequest) (WorkItem, error) {
	wi.TierRule = "runbook-definition"
	wi.Explanation = runbookExplanation(definition, req)
	wi.Summary = wi.Explanation.Sentence
	if err := o.save(wi); err != nil {
		return WorkItem{}, err
	}
	need, err := o.ApproversNeeded(wi)
	if err != nil {
		return wi, o.setState(&wi, StateFailed, "orchestrator", err.Error())
	}
	reason := fmt.Sprintf("no standing approval covers runbook %s/%s; a run of tier %s needs "+
		"%d approvers", definition.Pack, definition.Name, wi.Tier, need)
	if err := o.setState(&wi, StateAwaitingApproval, "orchestrator", reason); err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "approval.requested", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: "Approval needed: " + wi.Title,
		Data: map[string]any{"tier": wi.Tier, "rule": wi.TierRule,
			"sentence": wi.Explanation.Sentence, "approvers_required": need, "title": wi.Title}})
	return wi, nil
}

// ApproversNeeded is the number of distinct approvers that a work item needs now: the number
// of its tier. A run of a runbook that waits for a decision needs at least one, also for
// tier T1, whose changes need none.
func (o *Orchestrator) ApproversNeeded(wi WorkItem) (int, error) {
	settings, err := ApprovalSettings(o.Forge)
	if err != nil {
		return 0, err
	}
	if _, _, isRunbook := RunbookOf(wi); isRunbook {
		return settings.RunApprovers(wi.Tier), nil
	}
	return settings.Required(wi.Tier), nil
}

// runbookRequest is the request of a run as its work item recorded it. A run from before
// runbook.requested existed has its parameters in the event of its end.
func (o *Orchestrator) runbookRequest(wi WorkItem) (RunbookRequest, string, error) {
	packName, name, _ := RunbookOf(wi)
	events, err := o.Audit.Query(audit.Filter{WorkItem: wi.ID, Types: []string{
		"runbook.requested", "runbook.succeeded", "runbook.failed"}})
	if err != nil {
		return RunbookRequest{}, "", err
	}
	for _, event := range events {
		raw, recorded := event.Data["params"].(map[string]any)
		if !recorded && event.Data["params"] != nil {
			continue
		}
		// A request without inputs keeps no parameters, as it came.
		var params map[string]string
		for input, value := range raw {
			if params == nil {
				params = map[string]string{}
			}
			params[input], _ = value.(string)
		}
		signer, _ := event.Data["standing_approver"].(string)
		req := RunbookRequest{Env: wi.Env, Pack: packName, Name: name, Params: params}
		// The request names the person who asked; the end of an older run names the runner.
		if event.Type == "runbook.requested" {
			req.Actor = event.Actor
		}
		return req, signer, nil
	}
	return RunbookRequest{}, "", fmt.Errorf("%w: %s has no record of the inputs of its run. "+
		"Start the runbook on the Runbooks page", ErrConflict, wi.ID)
}

// runApproval is what the grant of a run names: the standing approval that covered it, or
// the people whose decision approved it, and the person who asked for the run.
type runApproval struct {
	approvers []string
	requester string
}

// runbookApproval returns what the grant of a run names.
func (o *Orchestrator) runbookApproval(wi WorkItem, req RunbookRequest, signer string) (
	runApproval, error) {
	if signer != "" {
		return runApproval{approvers: []string{broker.StandingPrefix + signer},
			requester: req.Actor}, nil
	}
	approvers, err := o.validApprovers(wi)
	return runApproval{approvers: approvers, requester: req.Actor}, err
}

// RunRequester returns the person who asked for a run of a runbook, and whether that person
// may approve it: only when one person approves alone. name is empty for a work item of
// another kind, and for a run from before the request was recorded.
func (o *Orchestrator) RunRequester(wi WorkItem) (name string, mayApprove bool, err error) {
	if _, _, isRunbook := RunbookOf(wi); !isRunbook {
		return "", false, nil
	}
	req, _, err := o.runbookRequest(wi)
	if errors.Is(err, ErrConflict) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	settings, err := ApprovalSettings(o.Forge)
	if err != nil {
		return "", false, err
	}
	return req.Actor, settings.OnePersonAlone(), nil
}

// runApprovers leaves the person who asked for a run of a runbook out of its approvers,
// unless one person approves alone. Settings that cannot be read count nobody.
func (o *Orchestrator) runApprovers(wi WorkItem, approvers []string) ([]string, error) {
	requester, mayApprove, err := o.RunRequester(wi)
	if err != nil || mayApprove || requester == "" {
		return approvers, err
	}
	return slices.DeleteFunc(approvers, func(name string) bool { return name == requester }),
		nil
}

// checkRunDecision refuses a decision that a run of a runbook does not take: a request for
// changes, since a run has no change to make, and an approval by the person who asked for
// the run, unless one person approves alone. That person can still reject the run.
func (o *Orchestrator) checkRunDecision(wi WorkItem, user User, d Decision) error {
	if _, _, isRunbook := RunbookOf(wi); !isRunbook {
		return nil
	}
	if d.Decision == "request_changes" {
		return fmt.Errorf("%w: %s is a run of a runbook and has no change to make: approve "+
			"or reject it", ErrInvalid, wi.ID)
	}
	if d.Decision != "approve" {
		return nil
	}
	requester, mayApprove, err := o.RunRequester(wi)
	if err != nil {
		return fmt.Errorf("%w: who may approve %s is not known: %v", ErrConflict, wi.ID, err)
	}
	if requester == user.Name && !mayApprove {
		return fmt.Errorf("%w: %s asked for %s, and the approval settings need another person "+
			"to approve it. Another approver decides; %s can still reject it", ErrForbidden,
			user.Name, wi.ID, user.Name)
	}
	return nil
}

// applyRunbook runs an approved run of a runbook: the script of the commit that the request
// named, with the parameters of the request, under a grant that names the standing
// approval or the approvers. The work item ends Done, or Failed with the reason.
func (o *Orchestrator) applyRunbook(ctx context.Context, wi WorkItem) (WorkItem, error) {
	if err := o.needsRunner(wi.Env); err != nil {
		return wi, o.fail(&wi, "orchestrator", err)
	}
	req, signer, err := o.runbookRequest(wi)
	if err != nil {
		return wi, o.fail(&wi, "orchestrator", err)
	}
	definition, err := o.runbookDefinition(wi.Commit, req.Pack, req.Name)
	if err != nil {
		return wi, o.fail(&wi, "orchestrator", err)
	}
	job, err := o.runbookJob(req, wi.Commit)
	if err != nil {
		return wi, o.fail(&wi, "orchestrator", err)
	}
	approval, err := o.runbookApproval(wi, req, signer)
	if err != nil {
		return WorkItem{}, err
	}
	wi.MaintenanceWindow = ""
	if err := o.setState(&wi, StateApplying, "orchestrator", "runbook started"); err != nil {
		return WorkItem{}, err
	}
	if runErr := o.execRunbook(ctx, wi, definition, job, approval); runErr != nil {
		return wi, o.setState(&wi, StateFailed, "runner", runErr.Error())
	}
	if err := o.setState(&wi, StateDone, "orchestrator", "runbook finished"); err != nil {
		return WorkItem{}, err
	}
	if o.Hooks.Applied != nil {
		o.Hooks.Applied(ctx, wi)
	}
	return wi, nil
}

// checkRunbookRun refuses to run a runbook run again when it did not fail, when it has no
// record of its inputs, or when its request would not pass the checks now.
func (o *Orchestrator) checkRunbookRun(wi WorkItem) (ActionCheck, error) {
	if !slices.Contains(againStates, wi.State) {
		return cannot(ErrConflict, "", "%s is in state %s. Only a run of a runbook that "+
			"failed runs again", wi.ID, wi.State), nil
	}
	req, _, err := o.runbookRequest(wi)
	if errors.Is(err, ErrConflict) {
		return cannot(ErrConflict, "", "%s has no record of the inputs of its run. Start the "+
			"runbook on the Runbooks page", wi.ID), nil
	}
	if err != nil {
		return ActionCheck{}, err
	}
	if _, _, err := o.requestDefinition(req.Pack, req.Name, req.Params); err != nil {
		return cannot(ErrConflict, "", "the runbook of %s cannot run with the same inputs "+
			"now: %v. Start it on the Runbooks page", wi.ID, err), nil
	}
	return possible, nil
}

// runbookAgain runs a run of a runbook that failed again: a new request with the same
// runbook, environment, parameters and title, which names the old work item in RetryOf.
// The incident that the old run was for records the new run.
// With a standing approval the new work item is Approved and the caller runs it with Apply;
// otherwise it waits for a decision.
func (o *Orchestrator) runbookAgain(old WorkItem, actor User) (WorkItem, error) {
	req, _, err := o.runbookRequest(old)
	if err != nil {
		return WorkItem{}, err
	}
	req.Actor, req.Title, req.RetryOf = actor.Name, old.Title, old.ID
	req.Trigger = fmt.Sprintf("Run again of %s by %s", old.ID, actor.Display)
	if req.Incident, err = o.incidentOfRun(old); err != nil {
		return WorkItem{}, err
	}
	wi, err := o.RequestRunbook(req)
	if err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "workitem.run_again", Actor: actor.Name, Env: old.Env,
		WorkItem: old.ID, Summary: fmt.Sprintf("%s runs again as %s", old.ID, wi.ID),
		Data: map[string]any{"run_again_as": wi.ID, "state": old.State}})
	return wi, nil
}
