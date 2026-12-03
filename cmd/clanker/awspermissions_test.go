package main

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

const vpcTable = `
entries:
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

const applierRole = "arn:aws:iam::111122223333:role/clanker/clanker-sandbox-applier-10-network"

// rehearseVPC rehearses the create of a network in 10-network of an environment whose layer
// 00-bootstrap has the outputs, and returns the rehearsal and the calls of the simulator.
func rehearseVPC(t *testing.T, outputs map[string]any, variables map[string]string) (
	permtable.Rehearsal, *permtabletest.IAM) {
	t.Helper()
	db := storetest.Open(t)
	if err := store.SetLayerOutputs(db, "sandbox", "00-bootstrap", outputs, "then"); err != nil {
		t.Fatal(err)
	}
	client := &permtabletest.IAM{Decide: func(string, string, string) types.EvaluationResult {
		return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
	}}
	o := options{cloud: "aws", aws: awsAPIs{iam: func(string) permtable.IAM { return client }}}
	table, err := permtable.Parse([]byte(vpcTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	env := orchestrator.EnvConfig{Name: "sandbox", Cloud: "aws", Region: "eu-west-1",
		Variables: variables}
	rehearsal := rehearseHook(db, o)(context.Background(), env, "10-network", table,
		[]permtable.Change{{Type: "aws_vpc", Action: "create"}})
	return rehearsal, client
}

func TestTheCoreRehearsesWithTheApplierRoleOfTheBootstrapAndTheRequiredTags(t *testing.T) {
	rehearsal, client := rehearseVPC(t, map[string]any{"identities": map[string]any{
		"applier-10-network": applierRole}},
		map[string]string{"TF_VAR_required_tags": `{"team":"test-team"}`})
	if rehearsal.Error != "" || rehearsal.Calls != 1 || len(client.Calls()) != 1 {
		t.Fatalf("rehearsal %+v, %d calls; want one allowed call", rehearsal,
			len(client.Calls()))
	}
	call := client.Calls()[0]
	if aws.ToString(call.PolicySourceArn) != applierRole ||
		call.ResourceArns[0] != "arn:aws:ec2:eu-west-1:111122223333:vpc/*" {
		t.Errorf("simulated %s on %v", aws.ToString(call.PolicySourceArn), call.ResourceArns)
	}
	context := contextOf(call)
	for key, want := range map[string]string{"aws:RequestTag/team": "test-team",
		"aws:RequestTag/clanker_env": "sandbox", "aws:TagKeys": "clanker_env,team",
		"aws:RequestedRegion": "eu-west-1"} {
		if context[key] != want {
			t.Errorf("context %s = %q, want %q", key, context[key], want)
		}
	}
}

// contextOf returns the context keys of a simulation with their values, joined.
func contextOf(call *iam.SimulatePrincipalPolicyInput) map[string]string {
	context := map[string]string{}
	for _, entry := range call.ContextEntries {
		context[aws.ToString(entry.ContextKeyName)] = strings.Join(entry.ContextKeyValues, ",")
	}
	return context
}

func TestARehearsalWithoutTheRoleOrWithBadTagsSaysWhy(t *testing.T) {
	cases := map[string]struct {
		outputs   map[string]any
		variables map[string]string
		want      string
	}{
		"no role": {map[string]any{}, nil,
			"identities of layer 00-bootstrap of sandbox has no role for applier-10-network"},
		"tags not a map": {map[string]any{"identities": map[string]any{
			"applier-10-network": applierRole}},
			map[string]string{"TF_VAR_required_tags": `["team"]`},
			"required_tags of the layers is not a map of strings"},
	}
	for name, c := range cases {
		rehearsal, client := rehearseVPC(t, c.outputs, c.variables)
		if !strings.Contains(rehearsal.Error, c.want) || len(client.Calls()) != 0 {
			t.Errorf("%s: rehearsal %+v, %d calls; want the error %q", name, rehearsal,
				len(client.Calls()), c.want)
		}
	}
}

func TestTheLocalTargetHasNoRehearsal(t *testing.T) {
	if rehearseHook(nil, options{cloud: "local"}) != nil {
		t.Fatal("the local target rehearses permissions")
	}
}
