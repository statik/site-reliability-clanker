package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// Plans that reach outside the environment. Every identifier is invented.
const (
	foreignDeletePlan = `{"resource_changes":[{"address":"aws_vpc.shared","mode":"managed",` +
		`"type":"aws_vpc","name":"shared","change":{"actions":["delete"],"before":` +
		`{"id":"vpc-0a1b2c3d4e5f60718","tags":{"team":"other"},"tags_all":{"team":"other"}},` +
		`"after":null,"importing":null}}]}`
	importOnlyPlan = `{"resource_changes":[{"address":"aws_s3_bucket.adopted","mode":"managed",` +
		`"type":"aws_s3_bucket","name":"adopted","change":{"actions":["no-op"],` +
		`"before":{"bucket":"an-invented-bucket"},"after":{"bucket":"an-invented-bucket"},` +
		`"importing":{"id":"an-invented-bucket"}}}]}`
)

// guardRunners answer the plan of a layer in plans with that plan JSON, and the other plans
// as outputRunners do.
type guardRunners struct {
	outputRunners
	plans map[string]string
}

func (r *guardRunners) Run(ctx context.Context, job jobspec.Job) (jobspec.Result, error) {
	planJSON, found := r.plans[job.Spec.Layer]
	if !found || job.Spec.Kind != jobspec.KindPlan {
		return r.outputRunners.Run(ctx, job)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs = append(r.jobs, job)
	plan := []byte("a plan of " + job.Spec.Layer + " that the plan guard refuses")
	return jobspec.Result{Status: jobspec.StatusOK, Plan: plan, PlanSHA256: jobspec.SHA256(plan),
		PlanJSON: []byte(planJSON)}, nil
}

// wantFailedByTheGuard checks that the work item failed because the plan guard refused the
// plan of the layer, and that the audit log has the refusal.
func wantFailedByTheGuard(t *testing.T, o *Orchestrator, id, layer, text string) {
	t.Helper()
	wi, err := o.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if wi.State != StateFailed {
		t.Fatalf("state %s, want %s", wi.State, StateFailed)
	}
	changes := eventsOf(t, o, id)["workitem.state_changed"]
	last := changes[len(changes)-1]
	reason, _ := last.Data["reason"].(string)
	wantReason := "the plan guard refused the plan of layer " + layer + ": " + text
	if last.Actor != "policy" || !strings.HasPrefix(reason, wantReason) {
		t.Errorf("the work item failed by %s with %q, want the policy with %q", last.Actor,
			reason, wantReason)
	}
	refused := eventsOf(t, o, id)["plan.refused"]
	if len(refused) != 1 || refused[0].Layer != layer || refused[0].Actor != "policy" ||
		!strings.Contains(refused[0].Summary, text) || refused[0].Data["refusals"] == nil {
		t.Errorf("plan.refused events = %+v, want one for %s with the refusals", refused, layer)
	}
	if verification, err := o.Audit.Verify(); err != nil || !verification.OK {
		t.Errorf("audit chain: %+v, %v", verification, err)
	}
}

func TestAPlanThatReachesOutsideItsEnvironmentFailsTheWorkItem(t *testing.T) {
	cases := map[string]struct{ plan, rule, text string }{
		"a foreign delete": {foreignDeletePlan, "foreign-change",
			"aws_vpc.shared: the plan destroys a resource whose tags do not include " +
				"clanker_env=aws-sandbox"},
		// Without the guard, this plan changes nothing and the work item would be done.
		"an import": {importOnlyPlan, "import",
			"aws_s3_bucket.adopted: the plan imports an existing resource"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
			o.Runners = &guardRunners{plans: map[string]string{"10-network": c.plan}}
			wi, err := planNew(t, o, sandbox.Name, []string{"10-network"})
			if !errors.Is(err, errPlanRefused) {
				t.Fatalf("error = %v, want the refusal of the plan guard", err)
			}
			wantFailedByTheGuard(t, o, wi.ID, "10-network", c.text)
			plans, err := o.Plans(wi.ID, false)
			if err != nil || len(plans) != 1 || len(plans[0].Policy.Refusals) != 1 ||
				plans[0].Policy.Refusals[0].Rule != c.rule {
				t.Errorf("plans = %+v, %v; want the saved plan with the refusal %s", plans, err,
					c.rule)
			}
			if requested := eventsOf(t, o, wi.ID)["approval.requested"]; len(requested) != 0 {
				t.Errorf("approval requested for a refused plan: %+v", requested)
			}
		})
	}
}

// refusedPlanWaiting stores a work item that waits for approval with a plan that the plan
// guard refused, as a core without the guard in its apply path would leave it.
func refusedPlanWaiting(t *testing.T, o *Orchestrator) string {
	t.Helper()
	commit, err := o.Forge.Head(PlatformRepo, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com')`); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DB.Exec(`INSERT INTO work_items (id, title, kind, env, layers, state, tier,
		commit_sha, created_at, updated_at) VALUES ('WI-0001', 'Change a layer', 'manual', $1,
		'["20-cluster"]', $2, 'T2', $3, 'then', 'then')`, sandbox.Name, StateAwaitingApproval,
		commit); err != nil {
		t.Fatal(err)
	}
	plan := []byte("a plan that adds a rule to a security group of another team")
	decision := `{"tier":"T2","rule":"normal-change","reasons":[],"create_only":true,` +
		`"refusals":[{"rule":"foreign-attachment","address":"aws_security_group_rule.api",` +
		`"text":"aws_security_group_rule.api: the plan attaches to the security group ` +
		`sg-0f0e0d0c0b0a09080"}]}`
	if _, err := o.DB.Exec(`INSERT INTO plans (work_item, layer, commit_sha, plan_sha256, plan,
		plan_json, facts, policy, created_at) VALUES ('WI-0001', '20-cluster', $1, $2, $3, '{}',
		'{"add": 1}', $4, 'then')`, commit, jobspec.SHA256(plan), plan, decision); err != nil {
		t.Fatal(err)
	}
	return "WI-0001"
}

func TestDecideRefusesToApproveAPlanThatThePlanGuardRefused(t *testing.T) {
	o, runners := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	t.Cleanup(o.WaitForApplies)
	id := refusedPlanWaiting(t, o)
	_, err := approve(t, o, id, "alice")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(),
		"the plan guard refused the plan of layer 20-cluster: aws_security_group_rule.api") {
		t.Fatalf("error = %v, want a refusal that names the plan guard", err)
	}
	o.WaitForApplies()
	if state := storedState(t, o, id); state != StateAwaitingApproval {
		t.Errorf("state %s, want %s", state, StateAwaitingApproval)
	}
	if refused := eventsOf(t, o, id)["approval.refused"]; len(refused) != 1 {
		t.Errorf("approval.refused events = %+v, want one", refused)
	}
	if recorded := eventsOf(t, o, id)["approval.recorded"]; len(recorded) != 0 {
		t.Errorf("an approval was recorded: %+v", recorded)
	}
	if len(runners.jobs) != 0 {
		t.Errorf("jobs ran: %+v", runners.jobs)
	}
	wi, err := o.Decide(context.Background(), id, Decision{User: "alice", Decision: "reject",
		Comment: "It changes a security group of another team"})
	if err != nil || wi.State != StateRejected {
		t.Errorf("reject: state %s, %v; want %s", wi.State, err, StateRejected)
	}
}

func TestADeferredLayerThatThePlanGuardRefusesFailsTheApply(t *testing.T) {
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	runners := &guardRunners{plans: map[string]string{"20-cluster": importOnlyPlan}}
	o.Runners = runners
	t.Cleanup(o.WaitForApplies)
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('bob', 'Bob Okafor', 'approver', 'bob@example.com')`); err != nil {
		t.Fatal(err)
	}
	wi, err := planNew(t, o, sandbox.Name, sandbox.BlankSlateLayers())
	if err != nil || wi.State != StateAwaitingApproval {
		t.Fatalf("state %s, %v; want %s", wi.State, err, StateAwaitingApproval)
	}
	for _, user := range []string{"alice", "bob"} {
		if _, err := approve(t, o, wi.ID, user); err != nil {
			t.Fatal(err)
		}
	}
	o.WaitForApplies()
	wantFailedByTheGuard(t, o, wi.ID, "20-cluster",
		"aws_s3_bucket.adopted: the plan imports an existing resource")
	var done []string
	for _, job := range runners.done() {
		done = append(done, job.Spec.Kind+" "+job.Spec.Layer)
	}
	want := "plan 10-network, apply 10-network, plan 20-cluster"
	if strings.Join(done, ", ") != want {
		t.Errorf("jobs: %s; want %s and nothing after the refused plan", strings.Join(done, ", "),
			want)
	}
	if requested := eventsOf(t, o, wi.ID)["approval.requested"]; len(requested) != 1 {
		t.Errorf("%d requests for approval, want the first one only", len(requested))
	}
}

func TestApplyPlanRefusesAPlanThatThePlanGuardRefused(t *testing.T) {
	issuer := &sessionIssuer{}
	o, runners := cloudOrchestrator(t, sandbox, issuer, "00-bootstrap")
	plan := Plan{Layer: "20-cluster", SHA256: "an-invented-hash", Policy: policy.Decision{
		Tier: "T2", Refusals: []policy.Refusal{{Rule: "import", Address: "aws_s3_bucket.adopted",
			Text: "aws_s3_bucket.adopted: the plan imports an existing resource"}}}}
	err := o.applyPlan(context.Background(), WorkItem{ID: "WI-0001", Env: sandbox.Name}, plan,
		[]string{"alice"})
	if !errors.Is(err, errPlanRefused) {
		t.Fatalf("error = %v, want the refusal of the plan guard", err)
	}
	if len(issuer.issued()) != 0 || len(runners.jobs) != 0 {
		t.Errorf("grants %+v and jobs %+v, want none", issuer.issued(), runners.jobs)
	}
}
