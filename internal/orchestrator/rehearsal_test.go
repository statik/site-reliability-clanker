package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
)

// networkTable is a permission table with the state and the network of 10-network.
const networkTable = `
entries:
  - layer: 10-network
    roles: [planner, applier]
    resource: s3 backend
    phases: [state]
    actions: [s3:ListBucket]
    arn: "arn:{partition}:s3:::clanker-{env}-state-{account}"
    source: [test]
  - layer: 10-network
    roles: [applier]
    resource: aws_vpc
    phases: [create]
    actions: [ec2:CreateVpc]
    arn: "arn:{partition}:ec2:{region}:{account}:vpc/*"
    context:
      aws:RequestTag/clanker_env: ["{env}"]
      aws:TagKeys: [clanker_env]
    source: [test]
`

// vpcPlan is the JSON form of a plan that creates a network.
const vpcPlan = `{"resource_changes": [{"address": "aws_vpc.main", "type": "aws_vpc",
	"name": "main", "change": {"actions": ["create"], "before": null, "after": {}}}]}`

// refuseCreateVpc refuses ec2:CreateVpc as a service control policy does, and allows the
// other calls.
func refuseCreateVpc(_, action, _ string) types.EvaluationResult {
	result := permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
	if action == "ec2:CreateVpc" {
		result = permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
		result.OrganizationsDecisionDetail = &types.OrganizationsDecisionDetail{}
	}
	return result
}

// rehearsingOrchestrator plans 10-network of the AWS sandbox with a plan that creates a
// network. Its hook Rehearse asks the fake simulator. table is committed to the platform
// repository when it is not empty.
func rehearsingOrchestrator(t *testing.T, table string) (*Orchestrator, *permtabletest.IAM) {
	t.Helper()
	o, runners := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	runners.result.PlanJSON = []byte(vpcPlan)
	if table != "" {
		if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
			Author: "test", Message: "Add the permission table",
			Files: map[string]string{permtable.Path: table}}); err != nil {
			t.Fatal(err)
		}
	}
	client := &permtabletest.IAM{Decide: refuseCreateVpc}
	o.Hooks.Rehearse = func(ctx context.Context, env EnvConfig, layer string,
		table permtable.Table, changes []permtable.Change) permtable.Rehearsal {
		return permtable.Rehearser{Vars: permtable.Vars{Partition: "aws",
			Account: "111122223333", Region: env.Region, Env: env.Name},
			Simulator: permtable.Simulator{IAM: client,
				RoleARN: func(role string) string {
					return "arn:aws:iam::111122223333:role/" + role
				},
				Pause: func(context.Context, time.Duration) error { return nil }},
		}.Rehearse(ctx, table, layer, changes)
	}
	return o, client
}

// plannedRehearsal plans 10-network of the sandbox, checks that the work item waits for
// approval, and returns it with the rehearsal of its plan.
func plannedRehearsal(t *testing.T, o *Orchestrator) (WorkItem, permtable.Rehearsal) {
	t.Helper()
	wi, err := planNew(t, o, sandbox.Name, []string{"10-network"})
	if err != nil || wi.State != StateAwaitingApproval {
		t.Fatalf("state %s, %v; the rehearsal must not stop the approval", wi.State, err)
	}
	plans, err := o.Plans(wi.ID, false)
	if err != nil || len(plans) != 1 || plans[0].Rehearsal == nil {
		t.Fatalf("plans %+v, %v; want one rehearsed plan", plans, err)
	}
	return wi, *plans[0].Rehearsal
}

// approvalWarnings returns the permission warnings of the request for approval.
func approvalWarnings(t *testing.T, o *Orchestrator, workItem string) []any {
	t.Helper()
	requested := eventsOf(t, o, workItem)["approval.requested"]
	if len(requested) != 1 {
		t.Fatalf("approval requests %+v, want one", requested)
	}
	warnings, _ := requested[0].Data["permission_warnings"].([]any)
	return warnings
}

const refusedVPC = "This apply would be refused: ec2:CreateVpc on " +
	"arn:aws:ec2:eu-west-1:111122223333:vpc/* by a service control policy of the organization"

func TestARefusalOfTheRehearsalIsOnThePlanAndInTheApprovalRequest(t *testing.T) {
	o, client := rehearsingOrchestrator(t, networkTable)
	wi, rehearsal := plannedRehearsal(t, o)
	if rehearsal.Role != "applier-10-network" || rehearsal.Calls != 2 ||
		len(rehearsal.Refusals) != 1 || rehearsal.Refusals[0].Text != refusedVPC {
		t.Fatalf("rehearsal %+v; want the refusal %q", rehearsal, refusedVPC)
	}
	if len(client.Calls()) != 2 {
		t.Errorf("%d simulations, want the state and the network", len(client.Calls()))
	}
	warnings := approvalWarnings(t, o, wi.ID)
	if len(warnings) != 1 || warnings[0] != "Layer 10-network: "+refusedVPC {
		t.Errorf("the approval request warns %v, want the refusal", warnings)
	}
	wantRecorded(t, o, wi.ID, refusedVPC)
}

// wantRecorded checks that the audit log and the log of the plan job have the refusal.
func wantRecorded(t *testing.T, o *Orchestrator, workItem, refusal string) {
	t.Helper()
	if rehearsed := eventsOf(t, o, workItem)["plan.rehearsed"]; len(rehearsed) != 1 {
		t.Errorf("events %v, want one plan.rehearsed", rehearsed)
	}
	if log := planJobLog(t, o, workItem); !strings.Contains(log, "permissions: "+refusal) {
		t.Errorf("the log of the plan job lacks the refusal:\n%s", log)
	}
}

func TestAnApproverCanApproveAPlanThatTheRehearsalWarnsAbout(t *testing.T) {
	o, _ := rehearsingOrchestrator(t, networkTable)
	t.Cleanup(o.WaitForApplies)
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('bob', 'Bob Okafor', 'approver', 'bob@example.com')`); err != nil {
		t.Fatal(err)
	}
	wi, err := planNew(t, o, sandbox.Name, []string{"10-network"})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"alice", "bob"} {
		if _, err := approve(t, o, wi.ID, user); err != nil {
			t.Fatalf("approval of %s: %v", user, err)
		}
	}
	o.WaitForApplies()
	if state := storedState(t, o, wi.ID); state != StateDone {
		t.Fatalf("state %s; want the approved apply done", state)
	}
}

func TestAPlanWithoutAPermissionTableSaysThatItWasNotRehearsed(t *testing.T) {
	o, client := rehearsingOrchestrator(t, "")
	wi, rehearsal := plannedRehearsal(t, o)
	if !strings.Contains(rehearsal.Error, "has no permission table") || len(client.Calls()) != 0 {
		t.Fatalf("rehearsal %+v, %d simulations; want one that says why it did not run",
			rehearsal, len(client.Calls()))
	}
	warnings := approvalWarnings(t, o, wi.ID)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "not rehearsed in full") {
		t.Errorf("warnings %v; want one that says the rehearsal did not run", warnings)
	}
}

func TestAPlanOnTheLocalTargetIsNotRehearsed(t *testing.T) {
	o, client := rehearsingOrchestrator(t, networkTable)
	o.Envs = map[string]EnvConfig{localEnv.Name: localEnv}
	wi, err := planNew(t, o, localEnv.Name, []string{Layers[0]})
	if err != nil {
		t.Fatal(err)
	}
	plans, err := o.Plans(wi.ID, false)
	if err != nil || len(plans) != 1 || plans[0].Rehearsal != nil || len(client.Calls()) != 0 {
		t.Fatalf("plans %+v, %v, %d simulations; want no rehearsal", plans, err,
			len(client.Calls()))
	}
}

// planJobLog returns the log of the plan job of a work item.
func planJobLog(t *testing.T, o *Orchestrator, workItem string) string {
	t.Helper()
	jobs, err := o.Jobs(workItem)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(jobs, func(job Job) bool { return job.Kind == "plan" })
	if index < 0 {
		t.Fatalf("jobs %+v, want a plan job", jobs)
	}
	log, err := o.JobLog(jobs[index].ID)
	if err != nil {
		t.Fatal(err)
	}
	return log
}
