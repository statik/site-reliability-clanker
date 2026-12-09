package orchestrator

import (
	"testing"

	"github.com/statik/site-reliability-clanker/internal/store"
)

// appliedNetwork plans 10-network of the environment, approves it with two approvers and
// waits for the apply.
func appliedNetwork(t *testing.T, o *Orchestrator, env string) WorkItem {
	t.Helper()
	t.Cleanup(o.WaitForApplies)
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('bob', 'Bob Okafor', 'approver', 'bob@example.com')`); err != nil {
		t.Fatal(err)
	}
	wi, err := planNew(t, o, env, []string{"10-network"})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"alice", "bob"} {
		if _, err := approve(t, o, wi.ID, user); err != nil {
			t.Fatalf("approval of %s: %v", user, err)
		}
	}
	o.WaitForApplies()
	return wi
}

func TestAnApplyOnAWSWaitsTheDelayOfCloudTrailForItsTrail(t *testing.T) {
	o, _ := rehearsingOrchestrator(t, networkTable)
	wi := appliedNetwork(t, o, sandbox.Name)
	if state := storedState(t, o, wi.ID); state != StateDone {
		t.Fatalf("state %s; want the apply done", state)
	}
	var layer, grant, commit, due, state string
	err := o.DB.QueryRow(`SELECT t.layer, t.grant_id, t.commit_sha, t.due_at, t.state
		FROM trail_checks t JOIN jobs j ON j.id = t.job
		WHERE t.work_item = $1 AND j.kind = 'apply'`, wi.ID).Scan(&layer, &grant, &commit,
		&due, &state)
	if err != nil {
		t.Fatalf("the trail check of the apply: %v", err)
	}
	wantDue := store.FormatTime(fixedClock{}.Now().Add(TrailDelay))
	if layer != "10-network" || grant == "" || commit != storedCommit(t, o, wi.ID) ||
		due != wantDue || state != "waiting" {
		t.Errorf("check of %s, grant %q, commit %s, due %s, %s; want 10-network due at %s",
			layer, grant, commit, due, state, wantDue)
	}
}

func TestAnApplyWithoutASessionOfSTSHasNoTrail(t *testing.T) {
	o, _ := cloudOrchestrator(t, sandbox, nil, "00-bootstrap")
	o.Runners = &outputRunners{}
	wi := appliedNetwork(t, o, sandbox.Name)
	if jobs, err := o.Jobs(wi.ID); err != nil || len(jobs) != 2 {
		t.Fatalf("jobs %+v, %v; want the plan and the apply that the broker refused", jobs, err)
	}
	var count int
	if err := o.DB.QueryRow(`SELECT count(*) FROM trail_checks`).Scan(&count); err != nil ||
		count != 0 {
		t.Fatalf("%d trail checks, %v; an apply without an issuer has no session", count, err)
	}
}

// storedCommit returns the commit of a work item.
func storedCommit(t *testing.T, o *Orchestrator, id string) string {
	t.Helper()
	wi, err := o.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return wi.Commit
}
