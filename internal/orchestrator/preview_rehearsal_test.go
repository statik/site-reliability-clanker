package orchestrator

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/statik/site-reliability-clanker/internal/layerpreview"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
)

// realTable returns the permission table of the repository.
func realTable(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile("../../platform/stacks/aws/permissions.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// refuseAction refuses one action as a service control policy does, and allows the others.
func refuseAction(refused string) func(_, action, _ string) types.EvaluationResult {
	return func(_, action, _ string) types.EvaluationResult {
		if action != refused {
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
		}
		result := permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
		result.OrganizationsDecisionDetail = &types.OrganizationsDecisionDetail{}
		return result
	}
}

func TestALayerPlannedAtApplyTimeIsRehearsedAndItsRefusalIsInTheApprovalRequest(t *testing.T) {
	o, client := rehearsingOrchestrator(t, realTable(t))
	commitPlatform(t, o)
	client.Decide = refuseAction("eks:CreateCluster")
	wi, previews := planPreviews(t, o, sandbox.BlankSlateLayers())
	var cluster layerpreview.Preview
	for _, preview := range previews {
		if preview.Rehearsal == nil || preview.Rehearsal.Calls == 0 {
			t.Errorf("%s: rehearsal %+v, want one with calls", preview.Layer, preview.Rehearsal)
		}
		if preview.Layer == "20-cluster" {
			cluster = preview
		}
	}
	refusals := cluster.Rehearsal.Refusals
	if len(refusals) != 1 || refusals[0].Action != "eks:CreateCluster" {
		t.Fatalf("refusals %+v, want eks:CreateCluster of the preview of 20-cluster", refusals)
	}
	warning := "Layer 20-cluster (planned at apply time): " + refusals[0].Text
	if warnings := approvalWarnings(t, o, wi.ID); !slices.Contains(warnings, any(warning)) {
		t.Errorf("the approval request warns %v, want %q", warnings, warning)
	}
	for _, event := range eventsOf(t, o, wi.ID)["plan.rehearsed"] {
		if event.Layer == "20-cluster" && event.Data["preview"] != true {
			t.Errorf("event %+v, want preview true", event.Data)
		}
	}
}

func TestTheHostStepsOfAPreviewOf50AppAreRehearsedForEachPack(t *testing.T) {
	o, client := rehearsingOrchestrator(t, realTable(t))
	wi, err := planNew(t, o, sandbox.Name, []string{"10-network"})
	if err != nil {
		t.Fatal(err)
	}
	client.Decide = refuseAction("ssm:SendCommand")
	preview := layerpreview.Preview{Layer: "50-app", Resources: []layerpreview.Resource{
		{Address: "module.app_one.terraform_data.host_step", Type: "terraform_data"},
		{Address: "module.app_two.terraform_data.licence", Type: "terraform_data"}}}
	rehearsal := o.rehearsePreview(context.Background(), wi, preview)
	if rehearsal == nil || len(rehearsal.Refusals) < 2 {
		t.Fatalf("rehearsal %+v, want refusals of SendCommand for both packs", rehearsal)
	}
	texts := ""
	for _, refusal := range rehearsal.Refusals {
		texts += refusal.Resource + "\n"
	}
	for _, pack := range []string{"deploy-one", "deploy-two", "kit-one-unit", "kit-two-unit"} {
		if !strings.Contains(texts, "-"+pack) {
			t.Errorf("the refusals lack the document of %s:\n%s", pack, texts)
		}
	}
}

func TestAPreviewWithAnErrorOrWithoutResourcesIsNotRehearsed(t *testing.T) {
	o, client := rehearsingOrchestrator(t, realTable(t))
	wi, err := planNew(t, o, sandbox.Name, []string{"10-network"})
	if err != nil {
		t.Fatal(err)
	}
	calls := len(client.Calls())
	for _, preview := range []layerpreview.Preview{
		{Layer: "20-cluster", Error: "cannot read", Resources: []layerpreview.Resource{}},
		{Layer: "20-cluster", Resources: []layerpreview.Resource{}}} {
		if got := o.rehearsePreview(context.Background(), wi, preview); got != nil {
			t.Errorf("preview %+v: rehearsal %+v, want none", preview, got)
		}
	}
	if len(client.Calls()) != calls {
		t.Errorf("%d new simulations, want none", len(client.Calls())-calls)
	}
}
