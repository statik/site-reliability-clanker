package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// vpcPlan is the JSON form of a plan that creates a network.
const vpcPlan = `{"resource_changes": [{"address": "aws_vpc.main", "type": "aws_vpc",
	"name": "main", "change": {"actions": ["create"], "before": null, "after": {}}}]}`

// planRunner answers each job with a plan that creates a network.
type planRunner struct{}

func (planRunner) Run(context.Context, jobspec.Job) (jobspec.Result, error) {
	plan := []byte("a plan that creates a network")
	return jobspec.Result{Plan: plan, PlanSHA256: jobspec.SHA256(plan),
		PlanJSON: []byte(vpcPlan)}, nil
}

const refusedVPC = "This apply would be refused: ec2:CreateVpc on " +
	"arn:aws:ec2:eu-west-1:111122223333:vpc/* by a service control policy of the organization"

// The approval page reads the rehearsal of each plan from the work item: the refusals that
// the IAM simulator gives for the table of the platform code at the commit of the plan.
func TestTheWorkItemShowsTheRefusalsOfTheRehearsal(t *testing.T) {
	handler, orch := withPlatform(t)
	env := orchestrator.EnvConfig{Name: "sandbox", Cloud: "aws", Region: "eu-west-1",
		Backend: map[string]string{"bucket": "clanker-sandbox-state", "region": "eu-west-1"}}
	orch.Envs[env.Name] = env
	orch.Runners = planRunner{}
	if err := store.SetLayerOutputs(orch.DB, env.Name, "00-bootstrap",
		map[string]any{"from": "bootstrap"}, "then"); err != nil {
		t.Fatal(err)
	}
	var tableEntries int
	orch.Hooks.Rehearse = func(_ context.Context, _ orchestrator.EnvConfig, layer string,
		table permtable.Table, changes []permtable.Change) permtable.Rehearsal {
		tableEntries = len(table.Entries)
		return permtable.Rehearsal{Role: "applier-" + layer, Calls: len(changes),
			Refusals: []permtable.Refusal{{Action: "ec2:CreateVpc", Text: refusedVPC}}}
	}
	wi, err := orch.Create(orchestrator.NewWorkItem{Title: "Deploy sandbox",
		Kind: orchestrator.KindBlankSlate, Env: env.Name, Layers: []string{"10-network"},
		Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if wi, err = orch.PlanWorkItem(context.Background(), wi.ID); err != nil ||
		wi.State != orchestrator.StateAwaitingApproval {
		t.Fatalf("state %s, %v; want %s", wi.State, err, orchestrator.StateAwaitingApproval)
	}
	if tableEntries == 0 {
		t.Fatal("the rehearsal did not get the permission table of the platform code")
	}
	rehearsal := rehearsalOfDetail(t, handler, wi.ID)
	if len(rehearsal.Refusals) != 1 || rehearsal.Refusals[0].Text != refusedVPC {
		t.Fatalf("rehearsal %+v; want the refusal", rehearsal)
	}
}

// rehearsalOfDetail returns the rehearsal of the one plan of the detail of a work item.
func rehearsalOfDetail(t *testing.T, handler http.Handler, workItem string) permtable.Rehearsal {
	t.Helper()
	answer := ask(handler, "GET", "/api/v1/work-items/"+workItem)
	var detail struct {
		Plans []struct {
			Rehearsal *permtable.Rehearsal `json:"rehearsal"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &detail); err != nil {
		t.Fatalf("status %d, %v: %s", answer.Code, err, answer.Body)
	}
	if len(detail.Plans) != 1 || detail.Plans[0].Rehearsal == nil {
		t.Fatalf("plans %s; want one with a rehearsal", answer.Body)
	}
	return *detail.Plans[0].Rehearsal
}
