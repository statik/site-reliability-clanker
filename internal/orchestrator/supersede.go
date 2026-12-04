package orchestrator

import (
	"fmt"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// verifiedAfterApply reports whether a work item ended Done after it applied layers and its
// verification passed. A work item that ended Done because its plans change nothing, and a
// runbook, an incident or a debug session, did not.
func (o *Orchestrator) verifiedAfterApply(wi WorkItem) (bool, error) {
	if wi.State != StateDone || len(wi.Layers) == 0 {
		return false, nil
	}
	outcome, err := o.Outcome(wi)
	if err != nil || outcome.From != StateVerifying {
		return false, err
	}
	return o.startedApply(wi.ID)
}

// unapplied returns the layers of a failed work item that it did not apply: each layer
// without an apply that succeeded. A work item that failed in its verification had every
// layer applied, also a layer whose plan changed nothing and so had no apply.
func (o *Orchestrator) unapplied(failed WorkItem) ([]string, error) {
	outcome, err := o.Outcome(failed)
	if err != nil {
		return nil, err
	}
	if outcome.From == StateVerifying || outcome.By == verifierActor {
		return []string{}, nil
	}
	jobs, err := o.Jobs(failed.ID)
	if err != nil {
		return nil, err
	}
	missing := []string{}
	for _, layer := range failed.Layers {
		applied := slices.ContainsFunc(jobs, func(job Job) bool {
			return job.Kind == jobspec.KindApply && job.Layer == layer && job.Status == "succeeded"
		})
		if !applied {
			missing = append(missing, layer)
		}
	}
	return missing, nil
}

// covers reports whether a later work item that ended Done after its verification covers
// a failed work item of the same environment: it applied at least one layer of the failed
// one, and every layer that the failed one did not apply. The verification checks the whole
// environment through the application, so its pass also verifies the layers that the failed
// one applied. The failure must come before the later work item ended.
func (o *Orchestrator) covers(later, failed WorkItem, doneSeq int64) (bool, error) {
	if failed.State != StateFailed || len(failed.Layers) == 0 {
		return false, nil
	}
	if _, shared := sharedLayer(later, failed); !shared {
		return false, nil
	}
	outcome, err := o.Outcome(failed)
	if err != nil || outcome.seq > doneSeq {
		return false, err
	}
	missing, err := o.unapplied(failed)
	if err != nil {
		return false, err
	}
	for _, layer := range missing {
		if !slices.Contains(later.Layers, layer) {
			return false, nil
		}
	}
	return true, nil
}

// A work item becomes Superseded in two ways. A failed work item is superseded when later
// work applied and verified what it did not (supersede). An update of the platform code that
// did not start its apply is superseded when the update of a newer release of its
// environment waits for approval or ended Done (supersedeOlderUpdates).

// supersededReason says why a failed work item no longer needs attention.
func supersededReason(later WorkItem) string {
	return fmt.Sprintf("%s ended Done: its verification checked the whole environment after "+
		"it applied %s", later.ID, strings.Join(later.Layers, ", "))
}

// supersede marks each failed work item that came before the later work item, which ended
// Done after its verification, and that it covers (see covers). Each one records
// workitem.superseded and moves from Failed to Superseded. It returns the work items that it
// marked.
func (o *Orchestrator) supersede(later WorkItem) ([]string, error) {
	outcome, err := o.Outcome(later)
	if err != nil {
		return nil, err
	}
	items, err := o.List()
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(items, func(wi WorkItem) bool { return wi.ID == later.ID })
	marked := []string{}
	if index < 0 {
		return marked, nil
	}
	for _, failed := range items[index+1:] {
		covered, err := o.covers(later, failed, outcome.seq)
		if err != nil {
			return marked, err
		}
		if !covered {
			continue
		}
		reason := supersededReason(later)
		o.emit(audit.Event{Type: "workitem.superseded", Actor: "orchestrator", Env: failed.Env,
			WorkItem: failed.ID, Summary: fmt.Sprintf("%s is superseded by %s", failed.ID,
				later.ID),
			Data: map[string]any{"superseded_by": later.ID, "layers": later.Layers}})
		if err := o.setState(&failed, StateSuperseded, "orchestrator", reason); err != nil {
			return marked, err
		}
		marked = append(marked, failed.ID)
	}
	return marked, nil
}

// SupersedeFailures marks the failed work items that later work superseded before this rule
// existed: for each work item that ended Done after its verification, from the oldest, it
// marks the earlier failures that it covers. It returns the work items that it marked. Call
// it at start; a second call marks nothing.
func (o *Orchestrator) SupersedeFailures() ([]string, error) {
	items, err := o.List()
	if err != nil {
		return nil, err
	}
	marked := []string{}
	for _, later := range slices.Backward(items) {
		verified, err := o.verifiedAfterApply(later)
		if err != nil {
			return marked, err
		}
		if !verified {
			continue
		}
		now, err := o.supersede(later)
		marked = append(marked, now...)
		if err != nil {
			return marked, err
		}
	}
	return marked, nil
}

// unappliedStates are the states of a work item that did not start its apply.
var unappliedStates = []string{StateDetected, StateDrafting, StatePlanned,
	StateAwaitingApproval, StateChangesRequested, StateApproved, StateScheduled}

// olderUpdate reports whether a work item is an update of the kind of newer, of the platform
// code or of the runbooks, of the environment of newer whose pull request came before the
// pull request of newer. The pull
// requests of the releases open in the order of the releases on the branch upstream, and a
// work item that runs again keeps the pull request of the old one, so the order of the pull
// requests is the order of the releases.
func olderUpdate(wi, newer WorkItem) bool {
	return wi.Kind == newer.Kind && wi.Env == newer.Env && wi.PRID != 0 &&
		wi.PRID < newer.PRID
}

// updateKinds are the kinds of the work items of the pull requests of a release: one for
// the platform repository and one for the runbooks repository. An update supersedes only
// older updates of its own kind.
var updateKinds = []string{KindPlatformUpdate, KindRunbooksUpdate}

// supersedes reports whether a work item supersedes the older updates of the platform code of
// its environment: it is an update with a pull request that waits for approval, or that
// ended Done because its plans change nothing.
func supersedes(newer WorkItem) bool {
	return slices.Contains(updateKinds, newer.Kind) && newer.PRID != 0 &&
		(newer.State == StateAwaitingApproval || newer.State == StateDone)
}

// supersedeOlderUpdates supersedes each older update of the platform code of the environment
// of newer that did not start its apply, when newer supersedes them (see supersedes). The
// pull request of newer merges the newer release with main, and main does not have the older
// release, so newer has the changes of each older update. An older update that applies or
// verifies now is left alone. Call it with the lock of the environment held, so that no
// apply of an older update starts at the same time. It returns the work items that it
// superseded.
func (o *Orchestrator) supersedeOlderUpdates(newer WorkItem) ([]string, error) {
	if !supersedes(newer) {
		return nil, nil
	}
	items, err := o.List()
	if err != nil {
		return nil, err
	}
	marked := []string{}
	for _, older := range items {
		if !olderUpdate(older, newer) || !slices.Contains(unappliedStates, older.State) {
			continue
		}
		superseded, err := o.supersedeUpdate(older.ID, newer)
		if err != nil {
			return marked, err
		}
		if superseded {
			marked = append(marked, older.ID)
		}
	}
	return marked, nil
}

// supersedeUpdate supersedes an older update of the platform code with newer when it did
// not start its apply: it closes its pull request, marks its plans superseded, records
// workitem.superseded and moves it to Superseded. It holds the lock of the decisions on the
// older update, so that no decision changes it at the same time. An older update that runs
// again as another work item is left alone: that work item has its pull request, and its
// own state decides. It reports whether it superseded the work item.
func (o *Orchestrator) supersedeUpdate(id string, newer WorkItem) (bool, error) {
	unlock := o.lockDecisions(id)
	defer unlock()
	older, err := o.Get(id)
	if err != nil || !slices.Contains(unappliedStates, older.State) {
		return false, err
	}
	if links, err := o.followers(older.ID); err != nil || links.RetriedBy != "" {
		return false, err
	}
	if err := o.Forge.ClosePull(older.PRID); err != nil {
		return false, fmt.Errorf("close pull request #%d of %s: %w", older.PRID, older.ID, err)
	}
	if _, err := o.DB.Exec(`UPDATE plans SET superseded = 1 WHERE work_item = $1`,
		older.ID); err != nil {
		return false, fmt.Errorf("mark the plans of %s superseded: %w", older.ID, err)
	}
	o.emit(audit.Event{Type: "workitem.superseded", Actor: "orchestrator", Env: older.Env,
		WorkItem: older.ID, Summary: fmt.Sprintf("%s is superseded by %s", older.ID, newer.ID),
		Data: map[string]any{"superseded_by": newer.ID, "layers": newer.Layers,
			"pr": older.PRID, "state": older.State}})
	older.MaintenanceWindow = ""
	what := "the platform code"
	if newer.Kind == KindRunbooksUpdate {
		what = "the runbooks and the policies"
	}
	reason := fmt.Sprintf("%s updates %s to a newer release, which has the changes of this "+
		"one. Pull request #%d is closed", newer.ID, what, older.PRID)
	return true, o.setState(&older, StateSuperseded, "orchestrator", reason)
}
