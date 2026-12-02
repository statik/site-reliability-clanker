package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// verifierActor is the actor of the verification in the audit log.
const verifierActor = "verifier"

// verifyAgainTimeout is how long a verification that a person asked for can run. The
// verification of the monitor waits up to ten minutes for the first answer of a new load
// balancer, then up to 90 seconds for a healthy application, then sends its canary.
const verifyAgainTimeout = 30 * time.Minute

// CheckVerifyAgain says whether a person can verify a work item again now. A work item can
// be verified again when it failed in its verification: it failed while it was in
// Verifying, after every layer was applied, or the verifier failed it, as after a rollback.
// It cannot when later work applied one of its layers, such as its rollback or a run again,
// because the environment then shows that work, or while an open work item of its
// environment changes one of its layers. The error is for a failure to read the records.
func (o *Orchestrator) CheckVerifyAgain(wi WorkItem) (ActionCheck, error) {
	return firstRefusal(wi, o.checkVerifyFailed, o.checkLaterApply, o.checkOpenWork)
}

// checkVerifyFailed refuses a work item that did not fail in its verification.
func (o *Orchestrator) checkVerifyFailed(wi WorkItem) (ActionCheck, error) {
	const only = "Only a work item that failed in its verification is verified again"
	if wi.State != StateFailed {
		return cannot(ErrConflict, "", "%s is in state %s. %s", wi.ID, wi.State, only), nil
	}
	outcome, err := o.Outcome(wi)
	if err != nil {
		return ActionCheck{}, err
	}
	if outcome.From == StateVerifying || outcome.By == verifierActor {
		return possible, nil
	}
	return cannot(ErrConflict, "", "%s failed during %s, before its verification. %s",
		wi.ID, outcome.From, only), nil
}

// checkLaterApply refuses a work item when a work item that came after it applied one of its
// layers, or started to: its rollback, its run again or other work.
func (o *Orchestrator) checkLaterApply(wi WorkItem) (ActionCheck, error) {
	items, err := o.List()
	if err != nil {
		return ActionCheck{}, err
	}
	for _, later := range items {
		if later.ID == wi.ID {
			break
		}
		layer, shared := sharedLayer(later, wi)
		if !shared {
			continue
		}
		applied, err := o.startedApply(later.ID)
		if err != nil {
			return ActionCheck{}, err
		}
		if applied {
			return cannot(ErrConflict, later.ID, "%s came after %s and applied layer %s of %s, "+
				"so a verification now would check that later work. Open %s instead",
				later.ID, wi.ID, layer, wi.Env, later.ID), nil
		}
	}
	return possible, nil
}

// sharedLayer returns the first layer of a that b also changes in the same environment.
func sharedLayer(a, b WorkItem) (string, bool) {
	if a.Env != b.Env {
		return "", false
	}
	for _, layer := range a.Layers {
		if slices.Contains(b.Layers, layer) {
			return layer, true
		}
	}
	return "", false
}

// startedApply reports whether a work item has an apply job, whatever its result.
func (o *Orchestrator) startedApply(id string) (bool, error) {
	jobs, err := o.Jobs(id)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(jobs, func(job Job) bool { return job.Kind == jobspec.KindApply }),
		nil
}

// VerifyAgain runs the verification of a work item that failed in it again, without a plan
// or an apply, for the person who asked. It records verify.requested, moves the work item
// from Failed to Verifying and returns it. The verification runs in the background with the
// lock of the environment, as after an apply: when it passes, the work item is Done and the
// hook Applied runs; when it fails, the work item is Failed again with the new reason. It
// never starts a rollback.
//
// A refusal wraps ErrConflict and says why.
func (o *Orchestrator) VerifyAgain(id string, actor User) (WorkItem, error) {
	o.startMu.Lock()
	defer o.startMu.Unlock()
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	check, err := o.CheckVerifyAgain(wi)
	if err != nil {
		return WorkItem{}, err
	}
	if !check.Possible {
		return WorkItem{}, fmt.Errorf("%w: %s", check.cause, check.Reason)
	}
	o.emit(audit.Event{Type: "verify.requested", Actor: actor.Name, Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("%s asked to verify %s again", actor.Display,
			wi.ID)})
	if err := o.setState(&wi, StateVerifying, actor.Name, "verify again"); err != nil {
		return WorkItem{}, err
	}
	o.applies.Go(func() { o.verifyAgainInBackground(wi) })
	return wi, nil
}

// verifyAgainInBackground runs the verification that VerifyAgain started and ends the work
// item. A failure to record the end is recorded as verify.error.
func (o *Orchestrator) verifyAgainInBackground(wi WorkItem) {
	ctx, cancel := context.WithTimeout(context.Background(), verifyAgainTimeout)
	defer cancel()
	unlock := o.lockEnv(wi.Env)
	defer unlock()
	var err error
	if result := o.runVerification(ctx, wi); result.OK {
		err = o.verified(ctx, &wi)
	} else {
		err = o.setState(&wi, StateFailed, verifierActor, result.Reason)
	}
	if err != nil {
		o.emit(audit.Event{Type: "verify.error", Actor: "orchestrator", Env: wi.Env,
			WorkItem: wi.ID, Summary: "Verify again stopped: " + err.Error()})
	}
}
