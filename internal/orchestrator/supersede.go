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
