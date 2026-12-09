package permtable_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/permtable"
)

var repositoryWorkloadTable = filepath.Join("..", "..", permtable.WorkloadPath)

// ofWorkloadScope tells whether a document is the scope of the roles of 20-cluster.
func ofWorkloadScope(document string) bool { return document == "scope_workload" }

func loadWorkloadTable(t *testing.T) permtable.WorkloadTable {
	t.Helper()
	table, err := permtable.LoadWorkloadTable(repositoryWorkloadTable)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestAWorkloadEntryNeedsAKnownRoleACallerAndASource(t *testing.T) {
	const valid = `
entries:
  - role: node
    caller: test caller
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [test]
`
	if _, err := permtable.ParseWorkload([]byte(valid), "test"); err != nil {
		t.Fatalf("a valid entry is refused: %v", err)
	}
	cases := map[string][2]string{
		"an unknown role":      {"role: node", "role: applier"},
		"no caller":            {"caller: test caller", "caller: ''"},
		"an action without :":  {"[eks:DescribeCluster]", "[DescribeCluster]"},
		"no source":            {"source: [test]", "source: []"},
		"an unknown field":     {"source: [test]", "source: [test]\n    layer: 20-cluster"},
		"a form that is wrong": {"source: [test]", "source: [test]\n    form: sure"},
	}
	for name, change := range cases {
		text := strings.Replace(valid, change[0], change[1], 1)
		if _, err := permtable.ParseWorkload([]byte(text), "test"); err == nil {
			t.Errorf("%s: the entry must be refused", name)
		}
	}
	if _, err := permtable.ParseWorkload([]byte("entries: []\n"), "test"); err == nil {
		t.Error("a table without entries must be refused")
	}
}

func TestEachActionOfAWorkloadEntryIsARequestOfItsRole(t *testing.T) {
	table, err := permtable.ParseWorkload([]byte(`
entries:
  - role: efs-csi
    caller: test caller
    actions: [elasticfilesystem:CreateAccessPoint, elasticfilesystem:TagResource]
    arn: "arn:{partition}:elasticfilesystem:{region}:{account}:file-system/*"
    context:
      aws:RequestTag/efs.csi.aws.com/cluster: ["true"]
    source: [test]
`), "test")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(permtable.Vars{Partition: "aws", Account: "000000000000",
		Region: "us-east-1", Env: "test-env"})
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[1].Action != "elasticfilesystem:TagResource" {
		t.Fatalf("requests %+v; want one for each action", requests)
	}
	request := requests[0]
	if request.Role != "efs-csi" ||
		request.Resource != "arn:aws:elasticfilesystem:us-east-1:000000000000:file-system/*" {
		t.Errorf("request %+v; want the role of the entry and its resolved ARN", request)
	}
	if got := request.Context["aws:ViaAWSService"]; !slices.Equal(got, []string{"false"}) {
		t.Errorf("aws:ViaAWSService %v; want false for a direct call", got)
	}
	if _, err := table.Requests(permtable.Vars{}); err != nil {
		t.Fatalf("empty values must still resolve: %v", err)
	}
}

// The scope of the roles of 20-cluster refuses every call on a resource that its
// not_resources lacks, and AWS can test a call on another ARN than the reference gives (#300,
// #398). No call of these roles was seen live yet, so each entry of a refused action must say
// how its form is known.
func TestEachCallThatTheScopeOfTheRolesOf20ClusterRefusesShowsHowItsFormIsKnown(t *testing.T) {
	denied := notResourceDenies(t, scopeDir, ofWorkloadRoles)
	if !matchesAny("eks-auth:AssumeRoleForPodIdentity", denied) {
		t.Fatalf("the Deny statements with not_resources of the roles of 20-cluster are %v; "+
			"they must refuse eks-auth:*, or this guard reads the wrong statements", denied)
	}
	for _, problem := range unverifiedWorkloadForms(loadWorkloadTable(t), denied) {
		t.Errorf("%s: the scope refuses this call on any ARN that it does not list; add the "+
			"source \"seen live #N\" if a live call showed the form, or form: guessed", problem)
	}
}

// unverifiedWorkloadForms returns each entry with an action that a Deny with not_resources
// refuses, and that neither a live call showed nor says that its form is a guess.
func unverifiedWorkloadForms(table permtable.WorkloadTable, denied []string) []string {
	var problems []string
	for _, entry := range table.Entries {
		if seenLiveSource(entry.Source) || entry.Form == permtable.FormGuessed {
			continue
		}
		for _, action := range entry.Actions {
			if matchesAny(action, denied) {
				problems = append(problems, entry.Title()+" "+action+" "+entry.ARN)
			}
		}
	}
	return problems
}

func TestAWorkloadEntryWithAnUnverifiedFormFailsTheGuard(t *testing.T) {
	table, err := permtable.ParseWorkload([]byte(`
entries:
  - role: node
    caller: unverified
    actions: [eks-auth:AssumeRoleForPodIdentity]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [SAR eks-auth AssumeRoleForPodIdentity]
  - role: node
    caller: guessed
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    form: guessed
    source: [SAR eks DescribeCluster]
  - role: node
    caller: seen
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: ["seen live #1"]
  - role: node
    caller: not refused
    actions: [ec2:DescribeInstances]
    arn: "*"
    source: [SAR ec2 DescribeInstances]
`), "test")
	if err != nil {
		t.Fatal(err)
	}
	problems := unverifiedWorkloadForms(table, []string{"eks:*", "eks-auth:*"})
	if len(problems) != 1 || !strings.Contains(problems[0], "unverified") {
		t.Fatalf("problems %q; want only the entry without a live call or a guessed form",
			problems)
	}
}

// A Deny of the scope of the roles of 20-cluster may refuse only calls that the table records:
// a statement for the calls of the VPC CNI, EKS or the controllers needs those calls in
// platform/stacks/aws/workload-permissions.yaml first (#356).
func TestEachDenyOfTheScopeOfTheRolesOf20ClusterHasRecordedCalls(t *testing.T) {
	patterns := denyActions(t, scopeDir, ofWorkloadScope, false)
	if len(patterns) == 0 {
		t.Fatal("the scope of the roles of 20-cluster has no Deny statement: this guard reads " +
			"the wrong document")
	}
	for _, pattern := range unrecordedPatterns(loadWorkloadTable(t), patterns) {
		t.Errorf("the scope of the roles of 20-cluster denies %s, and %s records no call of "+
			"it", pattern, permtable.WorkloadPath)
	}
}

// unrecordedPatterns returns each action pattern that no action of the table matches.
func unrecordedPatterns(table permtable.WorkloadTable, patterns []string) []string {
	var unrecorded []string
	for _, pattern := range patterns {
		recorded := false
		for _, entry := range table.Entries {
			recorded = recorded || slices.ContainsFunc(entry.Actions, func(action string) bool {
				return matchesAny(action, []string{pattern})
			})
		}
		if !recorded {
			unrecorded = append(unrecorded, pattern)
		}
	}
	return unrecorded
}

func TestADenyWithoutRecordedCallsFailsTheGuard(t *testing.T) {
	table, err := permtable.ParseWorkload([]byte(`
entries:
  - role: node
    caller: test
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [test]
`), "test")
	if err != nil {
		t.Fatal(err)
	}
	got := unrecordedPatterns(table, []string{"eks:*", "ec2:CreateNetworkInterface"})
	if !slices.Equal(got, []string{"ec2:CreateNetworkInterface"}) {
		t.Fatalf("unrecorded %v; want only ec2:CreateNetworkInterface", got)
	}
}
