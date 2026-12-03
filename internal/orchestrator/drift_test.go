package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/pack"
)

// driftOrchestrator has the local environment with 30-data and 40-platform applied, two
// approvers and a viewer. Its runner answers each job with a plan that changes nothing.
func driftOrchestrator(t *testing.T) (*Orchestrator, *fakeRunners) {
	t.Helper()
	o, runners := cloudOrchestrator(t, localEnv, &kubeconfigIssuer{}, "20-cluster", "30-data",
		"40-platform")
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice', 'approver', 'alice@example.com'),
		('bob', 'Bob', 'approver', 'bob@example.com'),
		('dave', 'Dave', 'viewer', 'dave@example.com')`); err != nil {
		t.Fatal(err)
	}
	return o, runners
}

// headRules returns the rules of drift at the head of the pull request of a work item.
func headRules(t *testing.T, o *Orchestrator, wi WorkItem) drift.Rules {
	t.Helper()
	files, paths := pullFiles(t, o, wi)
	if !slices.Equal(paths, []string{drift.Path("local")}) {
		t.Fatalf("the pull request changes %v", paths)
	}
	rules, err := drift.Parse([]byte(files[drift.Path("local")]))
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func approveAll(t *testing.T, o *Orchestrator, id string, users ...string) WorkItem {
	t.Helper()
	var wi WorkItem
	for _, user := range users {
		var err error
		if wi, err = o.Decide(context.Background(), id, Decision{User: user,
			Decision: "approve"}); err != nil {
			t.Fatal(err)
		}
	}
	o.WaitForApplies()
	wi, err := o.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return wi
}

var kyverno = DelegationRequest{Owner: "kyverno", Reason: "The policy adds the owner label",
	Labels: []string{"policy.example.com/*"}}

func TestADelegationIsAPullRequestOfTierT3ThatWaitsForTwoApprovals(t *testing.T) {
	o, runners := driftOrchestrator(t)
	wi, err := o.Delegate(context.Background(), "local", "alice", kyverno)
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if wi, err = o.Get(wi.ID); err != nil {
		t.Fatal(err)
	}
	if wi.Kind != KindDriftDelegate || wi.State != StateAwaitingApproval || wi.Tier != "T3" ||
		wi.TierRule != "delegation-change" || !slices.Equal(wi.Layers, RulesLayers) {
		t.Fatalf("a delegation whose plans change nothing: %+v", wi)
	}
	planned := []string{}
	for _, job := range runners.jobs {
		planned = append(planned, job.Layer)
		if job.Inspect {
			t.Error("the plan of a delegation reads objects")
		}
	}
	if !slices.Equal(planned, RulesLayers) {
		t.Errorf("planned %v", planned)
	}
	rules := headRules(t, o, wi)
	if len(rules.Delegate) != 1 || rules.Delegate[0].WorkItem != wi.ID ||
		rules.Delegate[0].RequestedBy != "alice" || rules.Delegate[0].Owner != "kyverno" {
		t.Fatalf("the rules of the pull request are %+v", rules)
	}
	wi = approveAll(t, o, wi.ID, "alice")
	if wi.State != StateAwaitingApproval {
		t.Fatalf("one approval of a tier T3 change applied it: %s", wi.State)
	}
	if wi = approveAll(t, o, wi.ID, "bob"); wi.State != StateDone {
		t.Fatalf("after two approvals the state is %s", wi.State)
	}
	onMain, err := o.Rules("local", "main")
	if err != nil || len(onMain.Delegate) != 1 {
		t.Fatalf("main has %+v, %v", onMain, err)
	}
	events, err := o.Audit.Query(audit.Filter{WorkItem: wi.ID,
		Types: []string{"drift.rules_changed"}})
	if err != nil || len(events) != 1 {
		t.Fatalf("events %+v, %v", events, err)
	}
	approvers, _ := events[0].Data["approvers"].([]any)
	if len(approvers) != 2 || events[0].Data["delegate"] != true {
		t.Errorf("the event of the change is %+v", events[0].Data)
	}
	if names, err := o.WorkItemApprovers(wi.ID); err != nil ||
		!slices.Equal(names, []string{"alice", "bob"}) {
		t.Errorf("the approvers of the delegation are %v, %v", names, err)
	}
}

func TestAViewerCannotDelegateAndABadPatternIsRefused(t *testing.T) {
	o, _ := driftOrchestrator(t)
	if _, err := o.Delegate(context.Background(), "local", "dave",
		kyverno); !errors.Is(err, ErrForbidden) {
		t.Errorf("a viewer delegates: %v", err)
	}
	bad := kyverno
	bad.Labels = []string{"clanker_env"}
	if _, err := o.Delegate(context.Background(), "local", "alice",
		bad); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "of the platform") {
		t.Errorf("a key of the platform is delegated: %v", err)
	}
	items, err := o.List()
	if err != nil || len(items) != 0 {
		t.Errorf("a refused delegation opened %+v, %v", items, err)
	}
}

func TestAHandWrittenEntryMustNameItsWorkItem(t *testing.T) {
	o, _ := driftOrchestrator(t)
	text := `{"delegate": [{"owner": "kyverno", "labels": ["team"], "reason": "why",
		"requested_by": "alice", "work_item": "WI-0999"}]}`
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "by-hand",
		Base: "main", Author: "alice", Message: "Delegate team",
		Files: map[string]string{drift.Path("local"): text}}); err != nil {
		t.Fatal(err)
	}
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: PlatformRepo, Branch: "by-hand",
		Title: "Delegate team", Author: "alice"}, "now")
	if err != nil {
		t.Fatal(err)
	}
	wi, err := o.Create(NewWorkItem{Title: "Delegate team", Kind: "change", Env: "local",
		Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.AttachPull(wi.ID, pr.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	wi, err = o.PlanWorkItem(context.Background(), wi.ID)
	if err == nil || !strings.Contains(err.Error(), "set its work_item to "+wi.ID) ||
		wi.State != StateFailed {
		t.Errorf("an entry that names another work item: %s, %v", wi.State, err)
	}
}

// waitingDrift makes a drift check of 40-platform that waits for a decision, with a report
// of a label that can be kept and an attribute that cannot.
func waitingDrift(t *testing.T, o *Orchestrator, runners *fakeRunners) WorkItem {
	t.Helper()
	plan := []byte("a plan that removes a label")
	runners.result = jobspec.Result{Plan: plan, PlanSHA256: jobspec.SHA256(plan),
		Inspected: true, Objects: []jobspec.Object{{ObjectRef: jobspec.ObjectRef{
			Resource: "namespace", Name: "paperboat"}}},
		PlanJSON: []byte(`{"resource_changes": [{"address": "module.platform.module.` +
			`pack[\"paperboat\"].kubernetes_namespace_v1.app", "type": "kubernetes_namespace_v1",
			"name": "app", "change": {"actions": ["update"],
			"before": {"metadata": [{"name": "paperboat", "labels": {"team": "a"}}]},
			"after": {"metadata": [{"name": "paperboat", "labels": {}}]}}}]}`)}
	check, err := o.Create(NewWorkItem{Title: "Drift check and reconciliation",
		Kind: KindDrift, Env: "local", Layers: []string{"40-platform"}, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if check, err = o.PlanWorkItem(context.Background(), check.ID); err != nil ||
		check.State != StateAwaitingApproval {
		t.Fatalf("the drift check is %s, %v", check.State, err)
	}
	report := drift.Report{Env: "local", WorkItem: check.ID, Unexpected: []drift.Difference{
		{ID: "u1", Layer: "40-platform", Kind: "Namespace", Name: "paperboat",
			Field: drift.FieldLabel, Key: "team", Environment: "a", Keepable: true},
		{ID: "u2", Layer: "40-platform", Kind: "ConfigMap", Name: "policy",
			Field: drift.FieldAttribute, Detail: "data.retention: 1 → 7"}}}
	if err := o.SaveDriftReport(report); err != nil {
		t.Fatal(err)
	}
	plan = []byte("a plan that changes nothing")
	runners.result = jobspec.Result{Plan: plan, PlanSHA256: jobspec.SHA256(plan),
		PlanJSON: []byte(`{"resource_changes": []}`)}
	return check
}

func TestADriftCheckReadsTheObjectsAndTheSuppliedSecrets(t *testing.T) {
	o, runners := driftOrchestrator(t)
	rules := `{"delegate": [{"owner": "external-secrets", "secrets": ["harbor/harbor-inputs"],
		"reason": "vault", "requested_by": "alice", "work_item": "WI-0001"}]}`
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Rules", Files: map[string]string{
			drift.Path("local"): rules}}); err != nil {
		t.Fatal(err)
	}
	check := waitingDrift(t, o, runners)
	if len(runners.jobs) != 1 || !runners.jobs[0].Inspect ||
		!slices.Equal(runners.jobs[0].InspectMore, []jobspec.ObjectRef{{Resource: "secret",
			Namespace: "harbor", Name: "harbor-inputs"}}) {
		t.Fatalf("the job of the drift check is %+v", runners.jobs)
	}
	plans, err := o.Plans(check.ID, false)
	if err != nil || len(plans) != 1 {
		t.Fatal(plans, err)
	}
	objects, inspected, err := o.PlanObjects(plans[0].ID)
	if err != nil || !inspected || len(objects) != 1 || objects[0].Name != "paperboat" {
		t.Errorf("the objects of the plan are %+v, %v, %v", objects, inspected, err)
	}
}

func TestKeepThisChangeRejectsTheCheckAndOpensAPullRequestOfTierT2(t *testing.T) {
	o, runners := driftOrchestrator(t)
	check := waitingDrift(t, o, runners)
	if _, err := o.KeepDrift(context.Background(), "local", check.ID, "alice", "needed",
		[]string{"u2"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "cannot write") {
		t.Errorf("an attribute is kept: %v", err)
	}
	if _, err := o.KeepDrift(context.Background(), "local", check.ID, "alice", " ",
		[]string{"u1"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a keep without a reason: %v", err)
	}
	wi, err := o.KeepDrift(context.Background(), "local", check.ID, "alice",
		"The security policy needs the team label", []string{"u1"})
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if check, err = o.Get(check.ID); err != nil || check.State != StateRejected {
		t.Fatalf("the drift check is %s, %v", check.State, err)
	}
	approvals, err := o.Approvals(check.ID)
	if err != nil || len(approvals) != 1 || !strings.Contains(approvals[0].Comment, wi.ID) {
		t.Errorf("the rejection does not name %s: %+v, %v", wi.ID, approvals, err)
	}
	if wi, err = o.Get(wi.ID); err != nil {
		t.Fatal(err)
	}
	if wi.Kind != KindDriftKeep || wi.State != StateAwaitingApproval || wi.Tier != "T2" ||
		wi.TierRule != "kept-change" {
		t.Fatalf("the kept change is %+v", wi)
	}
	rules := headRules(t, o, wi)
	if len(rules.Keep) != 1 || rules.Keep[0].Namespace != "paperboat" ||
		rules.Keep[0].Labels["team"] != "a" || rules.Keep[0].WorkItem != wi.ID {
		t.Errorf("the kept entry is %+v", rules.Keep)
	}
	if _, err := o.KeepDrift(context.Background(), "local", check.ID, "alice", "again",
		[]string{"u1"}); !errors.Is(err, ErrConflict) {
		t.Errorf("a rejected check is kept again: %v", err)
	}
}

func TestADelegationOfADriftCheckWaitsWhenOtherWorkHoldsTheLayers(t *testing.T) {
	o, runners := driftOrchestrator(t)
	check := waitingDrift(t, o, runners)
	other, err := o.Create(NewWorkItem{Title: "Other", Kind: "change", Env: "local",
		Layers: []string{"30-data"}, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	req := kyverno
	req.Drift = check.ID
	if _, err := o.Delegate(context.Background(), "local", "alice",
		req); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), other.ID) {
		t.Errorf("a delegation beside open work: %v", err)
	}
	if check, err = o.Get(check.ID); err != nil || check.State != StateAwaitingApproval {
		t.Errorf("a refused delegation changed the drift check: %s, %v", check.State, err)
	}
}

func TestARemovalOfADelegationIsAPullRequestOfTierT3(t *testing.T) {
	o, _ := driftOrchestrator(t)
	rules := `{"delegate": [{"owner": "kyverno", "labels": ["team"], "reason": "why",
		"requested_by": "alice", "work_item": "WI-0007"}]}`
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Rules", Files: map[string]string{
			drift.Path("local"): rules}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.RemoveDelegation(context.Background(), "local", "alice", "WI-0008",
		"gone"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a removal of a delegation that does not exist: %v", err)
	}
	wi, err := o.RemoveDelegation(context.Background(), "local", "alice", "WI-0007",
		"The policy engine is gone")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if wi, err = o.Get(wi.ID); err != nil || wi.Tier != "T3" || wi.State != StateAwaitingApproval {
		t.Fatalf("the removal is %+v, %v", wi, err)
	}
	if rules := headRules(t, o, wi); len(rules.Delegate) != 0 {
		t.Errorf("the head keeps %+v", rules.Delegate)
	}
}

func TestTheRulesFileTouchesTheLayersThatReadIt(t *testing.T) {
	touched := pathLayers("aws", []string{drift.Path("prod")})
	if len(touched) != len(RulesLayers) || !touched["30-data"] || !touched["40-platform"] {
		t.Errorf("the rules file touches %v", touched)
	}
}

func TestASuppliedSecretOpensNoWorkItemOfNewInputs(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	o.InputRevisions = map[string]uint32{"paperboat": 5}
	changed, _, err := o.changedInputs("local")
	if err != nil || len(changed) != 1 {
		t.Fatalf("inputs that the layer never wrote: %v, %v", changed, err)
	}
	rules := `{"delegate": [{"owner": "external-secrets", "secrets": ["paperboat/paperboat-inputs"],
		"reason": "vault", "requested_by": "alice", "work_item": "WI-0001"}]}`
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Rules", Files: map[string]string{
			drift.Path("local"): rules}}); err != nil {
		t.Fatal(err)
	}
	if changed, _, err = o.changedInputs("local"); err != nil || len(changed) != 0 {
		t.Errorf("a pack whose Secret another tool supplies has new inputs: %v, %v", changed,
			err)
	}
	if owner, err := o.InputsOwner("local", "paperboat"); err != nil ||
		owner != "external-secrets" {
		t.Errorf("the owner of the inputs is %q, %v", owner, err)
	}
}

func TestAPackWhoseSecretAnotherToolSuppliesIsAddedWithoutItsSetting(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	o.PackInputs = func(pack.Pack) error { return errors.New("set CLANKER_PACK_NGINX_TOKEN") }
	if _, err := o.AddPack(context.Background(), "local", "nginx", "alice"); !errors.Is(err,
		ErrInvalid) || !strings.Contains(err.Error(), "CLANKER_PACK_NGINX_TOKEN") {
		t.Fatalf("a pack without its setting is added: %v", err)
	}
	rules := `{"delegate": [{"owner": "external-secrets", "secrets": ["nginx/nginx-inputs"],
		"reason": "vault", "requested_by": "alice", "work_item": "WI-0001"}]}`
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Rules", Files: map[string]string{
			drift.Path("local"): rules}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.AddPack(context.Background(), "local", "nginx", "alice"); err != nil {
		t.Errorf("a pack whose Secret another tool supplies is refused: %v", err)
	}
	o.WaitForApplies()
}

func TestADelegationThatRunsAgainKeepsTheWorkItemOfItsEntry(t *testing.T) {
	o, runners := driftOrchestrator(t)
	runners.err = errors.New("the plan failed")
	first, err := o.Delegate(context.Background(), "local", "alice", kyverno)
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if first, err = o.Get(first.ID); err != nil || first.State != StateFailed {
		t.Fatalf("the first delegation is %s, %v", first.State, err)
	}
	runners.err = nil
	alice, err := o.GetUser("alice")
	if err != nil {
		t.Fatal(err)
	}
	again, err := o.RunAgain(first.ID, alice)
	if err != nil {
		t.Fatal(err)
	}
	if again, err = o.PlanWorkItem(context.Background(), again.ID); err != nil ||
		again.State != StateAwaitingApproval || again.Tier != "T3" {
		t.Fatalf("the delegation that runs again is %s %s, %v", again.State, again.Tier, err)
	}
	if again = approveAll(t, o, again.ID, "alice", "bob"); again.State != StateDone {
		t.Fatalf("after two approvals the state is %s", again.State)
	}
	if names, err := o.WorkItemApprovers(first.ID); err != nil ||
		!slices.Equal(names, []string{"alice", "bob"}) {
		t.Errorf("the approvers of the entry of %s are %v, %v", first.ID, names, err)
	}
}

func TestAMergedChangeOfTheRulesSupersedesAWaitingDriftCheck(t *testing.T) {
	o, runners := driftOrchestrator(t)
	wi, err := o.Delegate(context.Background(), "local", "alice", DelegationRequest{
		Owner: "external-secrets", Reason: "vault", Secrets: []string{"harbor/harbor-inputs"}})
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	// The nightly check plans while the delegation waits for its approvals.
	check := waitingDrift(t, o, runners)
	if wi = approveAll(t, o, wi.ID, "alice", "bob"); wi.State != StateDone {
		t.Fatalf("the delegation is %s", wi.State)
	}
	if check, err = o.Get(check.ID); err != nil || check.State != StateSuperseded {
		t.Fatalf("the drift check that planned before the merge is %s, %v", check.State, err)
	}
	if _, err := o.Decide(context.Background(), check.ID, Decision{User: "bob",
		Decision: "approve"}); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), wi.ID+" superseded it") {
		t.Errorf("an approval of the superseded check: %v", err)
	}
}

func TestRulesThatAreNotValidCountAsNoneAndStopEachAction(t *testing.T) {
	o, _ := driftOrchestrator(t)
	rules := `{"delegate": [{"owner": "kyverno", "secrets": ["harbor/harbor-inputs"],
		"labels": ["clanker_env"], "reason": "why", "requested_by": "alice",
		"work_item": "WI-0001"}]}`
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Rules", Files: map[string]string{
			drift.Path("local"): rules}}); err != nil {
		t.Fatal(err)
	}
	if owner, err := o.InputsOwner("local", "harbor"); err != nil || owner != "" {
		t.Errorf("rules that are not valid name the owner %q, %v", owner, err)
	}
	if _, err := o.Delegate(context.Background(), "local", "alice",
		kyverno); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "mend") {
		t.Errorf("a delegation on rules that are not valid: %v", err)
	}
}

func TestAFailedVerificationDoesNotRollBackAChangeOfTheRules(t *testing.T) {
	o, _ := driftOrchestrator(t)
	o.Hooks.Verify = func(context.Context, WorkItem) (VerifyResult, error) {
		return VerifyResult{OK: false, Reason: "an application does not answer"}, nil
	}
	wi, err := o.Delegate(context.Background(), "local", "alice", kyverno)
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if wi = approveAll(t, o, wi.ID, "alice", "bob"); wi.State != StateFailed {
		t.Fatalf("the delegation is %s after a failed verification", wi.State)
	}
	if rules, err := o.Rules("local", "main"); err != nil || len(rules.Delegate) != 1 {
		t.Errorf("main lost the delegation: %+v, %v", rules, err)
	}
	events, err := o.Audit.Query(audit.Filter{WorkItem: wi.ID,
		Types: []string{"rollback.refused"}})
	if err != nil || len(events) != 1 ||
		!strings.Contains(events[0].Summary, "rules of drift") {
		t.Errorf("the refusal of the rollback is %+v, %v", events, err)
	}
}
