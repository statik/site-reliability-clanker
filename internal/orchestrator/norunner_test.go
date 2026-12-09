package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

// googleCloud is an environment whose control plane has no runner yet.
var googleCloud = EnvConfig{Name: "gcp-dev", Cloud: "gcp", Region: "us-central1",
	NoRunner: "Google Cloud has no runner yet: slice 6 of #388"}

// A plan in an environment without a runner fails at its start with the reason of the
// environment: no grant, no job and no runner. The work item ends Failed with the reason,
// by the orchestrator.
func TestAPlanInAnEnvironmentWithoutARunnerFailsWithTheReason(t *testing.T) {
	o, runners := cloudOrchestrator(t, googleCloud, &sessionIssuer{})
	wi, err := planNew(t, o, googleCloud.Name, googleCloud.BlankSlateLayers())
	if !errors.Is(err, ErrNoRunner) || err.Error() != googleCloud.NoRunner {
		t.Fatalf("error = %v, want the reason %q", err, googleCloud.NoRunner)
	}
	if wi.State != StateFailed {
		t.Errorf("state = %s, want %s", wi.State, StateFailed)
	}
	if len(runners.jobs) != 0 {
		t.Errorf("jobs = %+v, want none", runners.jobs)
	}
	jobs, err := o.Jobs(wi.ID)
	if err != nil || len(jobs) != 0 {
		t.Errorf("recorded jobs = %+v, %v; want none", jobs, err)
	}
	events, err := o.Audit.Query(audit.Filter{WorkItem: wi.ID})
	if err != nil {
		t.Fatal(err)
	}
	failed := false
	for _, event := range events {
		switch event.Type {
		case "grant.issued", "plan.created", "plan.failed":
			t.Errorf("event %s %q: a step that needs a runner went on", event.Type,
				event.Summary)
		case "workitem.state_changed":
			failed = failed || (event.Actor == "orchestrator" &&
				event.Data["to"] == StateFailed && event.Data["reason"] == googleCloud.NoRunner)
		}
	}
	if !failed {
		t.Errorf("no event says that the orchestrator failed the work item with the reason: %+v",
			events)
	}
}

// The first deployment names the reason, and the other steps that need a runner refuse
// with it too.
func TestAnEnvironmentWithoutARunnerRefusesEachStepThatNeedsOne(t *testing.T) {
	o, runners := cloudOrchestrator(t, googleCloud, nil)
	blocker, err := o.StartBlocker(googleCloud.Name, nil)
	if err != nil || blocker != googleCloud.NoRunner {
		t.Errorf("start blocker = %q, %v; want the reason", blocker, err)
	}
	wi, err := o.Create(NewWorkItem{Title: "Debug", Kind: KindIncident, Env: googleCloud.Name,
		Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.DebugSession(context.Background(), wi, "carol", "look"); !errors.Is(err,
		ErrNoRunner) {
		t.Errorf("debug session: %v, want the reason", err)
	}
	if err := o.applyPlan(context.Background(), wi, Plan{Layer: "10-network"},
		[]string{"carol"}); !errors.Is(err, ErrNoRunner) {
		t.Errorf("apply: %v, want the reason", err)
	}
	if len(runners.jobs) != 0 {
		t.Errorf("jobs = %+v, want none", runners.jobs)
	}
	other := googleCloud
	other.NoRunner = ""
	o.Envs[other.Name] = other
	if blocker, err := o.StartBlocker(other.Name, nil); err != nil || blocker != "" {
		t.Errorf("an environment with a runner: start blocker = %q, %v", blocker, err)
	}
}
