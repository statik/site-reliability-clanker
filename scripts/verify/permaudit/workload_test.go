package main

import (
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/iampolicy"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// workloadTable has one call of the node role on the cluster of the environment, one on
// another cluster, one that the boundary does not allow and one that tests a tag that the
// entry does not give.
const workloadTable = `
entries:
  - role: node
    caller: own cluster
    actions: [eks-auth:AssumeRoleForPodIdentity]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [test]
  - role: node
    caller: other cluster
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/other"
    source: [test]
  - role: cluster
    caller: outside the boundary
    actions: [sqs:SendMessage]
    arn: "*"
    source: [test]
  - role: efs-csi
    caller: tag
    actions: [elasticfilesystem:DeleteAccessPoint]
    arn: "*"
    source: [test]
`

func workloadPolicies(t *testing.T) RenderedRoles {
	t.Helper()
	boundary := mustPolicy(t, "env-boundary", `{"Statement":{"Effect":"Allow",
		"Action":["eks:*","eks-auth:*","elasticfilesystem:*"],"Resource":"*"}}`)
	scope := mustPolicy(t, "env-scope-workload", `{"Statement":[
		{"Sid":"Own","Effect":"Deny","Action":["eks:*","eks-auth:*"],
		 "NotResource":"arn:aws:eks:*:000000000000:cluster/clanker-test-env"},
		{"Sid":"Tag","Effect":"Deny","Action":"elasticfilesystem:DeleteAccessPoint","Resource":"*",
		 "Condition":{"StringNotEquals":{"aws:ResourceTag/clanker_env":"test-env"}}}]}`)
	roles := RenderedRoles{}
	for _, role := range permtable.WorkloadRoles {
		roles[role] = iampolicy.RolePolicies{Identity: []iampolicy.Policy{scope},
			Boundary: &boundary}
	}
	return roles
}

func TestACallOfARoleOf20ClusterPassesWhenNoDenyRefusesItAndTheBoundaryAllowsIt(t *testing.T) {
	table, err := permtable.ParseWorkload([]byte(workloadTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(permtable.Vars{Partition: "aws", Account: "000000000000",
		Region: "us-east-1", Env: "test-env"})
	if err != nil {
		t.Fatal(err)
	}
	verdicts, err := CheckWorkload(requests, workloadPolicies(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []permtable.Outcome{permtable.Pass, permtable.Fail, permtable.Fail, Unmodeled}
	for i, verdict := range verdicts {
		if verdict.Outcome != want[i] {
			t.Errorf("%s: outcome %s, want %s (%s)", table.Entries[i].Caller, verdict.Outcome,
				want[i], verdict.Result.Describe())
		}
	}
	var report strings.Builder
	if failures := WriteWorkloadReport(&report, table, verdicts); failures != 3 {
		t.Fatalf("%d failures, want 3:\n%s", failures, report.String())
	}
	for _, text := range []string{"role node: 1 not refused, 1 failures",
		"env-scope-workload / Own", "the boundary does not allow it",
		"neither sets nor lists in absent"} {
		if !strings.Contains(report.String(), text) {
			t.Errorf("the report lacks %q:\n%s", text, report.String())
		}
	}
}

func TestTheCheckOfTheRolesOf20ClusterNeedsTheirPolicies(t *testing.T) {
	request := permtable.Request{Role: "node", Action: "eks:DescribeCluster", Resource: "*"}
	if _, err := CheckWorkload([]permtable.Request{request}, RenderedRoles{}); err == nil {
		t.Fatal("a role without rendered policies must be an error")
	}
}
