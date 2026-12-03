package permtable_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/permtable"
)

var testVars = permtable.Vars{Partition: "aws", Account: "000000000000", Region: "us-east-1",
	Env: "test-env"}

// repositoryTable is the table of this repository.
var repositoryTable = filepath.Join("..", "..", permtable.Path)

func writeTable(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "permissions.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const oneEntry = `
x-anchors:
  tags: &tags [clanker_env, clanker_layer]
entries:
  - layer: 20-cluster
    roles: [planner, applier]
    resource: aws_eks_node_group
    phases: [create]
    actions: [ec2:RunInstances, ec2:CreateTags]
    arn: "arn:{partition}:ec2:{region}:{account}:instance/*"
    context:
      aws:RequestTag/clanker_env: ["{env}"]
      aws:TagKeys: *tags
    source: [test]
`

func TestPlaceholdersResolve(t *testing.T) {
	table, err := permtable.LoadTable(writeTable(t, oneEntry))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, map[string]string{"cost-center": "42"})
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, request := range requests {
		calls = append(calls, request.Role+" "+request.Action+" "+request.Resource)
	}
	instance := " arn:aws:ec2:us-east-1:000000000000:instance/*"
	wantCalls := []string{"planner ec2:RunInstances" + instance,
		"planner ec2:CreateTags" + instance, "applier-20-cluster ec2:RunInstances" + instance,
		"applier-20-cluster ec2:CreateTags" + instance}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls %v, want %v", calls, wantCalls)
	}
	first := requests[0]
	want := map[string][]string{
		"aws:RequestTag/clanker_env": {"test-env"},
		"aws:RequestTag/cost-center": {"42"},
		"aws:TagKeys":                {"clanker_env", "clanker_layer", "cost-center"},
		"aws:ViaAWSService":          {"false"},
	}
	if !reflect.DeepEqual(first.Context, want) {
		t.Fatalf("context %v, want %v", first.Context, want)
	}
	if first.ViaService() {
		t.Fatal("a call without aws:ViaAWSService is a direct call")
	}
}

// The debugger and the runbook roles keep their names: only applier gets the layer.
func TestTheRolesOfAHostKeepTheirNames(t *testing.T) {
	text := strings.Replace(oneEntry, "[planner, applier]", "[debugger, runbook]", 1)
	table, err := permtable.LoadTable(writeTable(t, text))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, request := range requests {
		if !slices.Contains(roles, request.Role) {
			roles = append(roles, request.Role)
		}
	}
	if !reflect.DeepEqual(roles, []string{"debugger", "runbook"}) {
		t.Fatalf("roles %v, want [debugger runbook]", roles)
	}
}

func TestUnknownPlaceholderIsRefused(t *testing.T) {
	text := strings.Replace(oneEntry, "{account}", "{acount}", 1)
	table, err := permtable.LoadTable(writeTable(t, text))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := table.Requests(testVars, nil); err == nil ||
		!strings.Contains(err.Error(), "{acount}") {
		t.Fatalf("an unknown placeholder must be refused: %v", err)
	}
}

func TestTheTableIsChecked(t *testing.T) {
	beforeSource := func(line string) string {
		return strings.Replace(oneEntry, "    source:", line+"\n    source:", 1)
	}
	cases := map[string]string{
		"layer":          strings.Replace(oneEntry, "layer: 20-cluster", "layer: 60-extra", 1),
		"role":           strings.Replace(oneEntry, "[planner, applier]", "[observer]", 1),
		"phase":          strings.Replace(oneEntry, "phases: [create]", "phases: [later]", 1),
		"action":         strings.Replace(oneEntry, "ec2:CreateTags]", "CreateTags]", 1),
		"expect":         beforeSource("    expect: maybe"),
		"unknown field":  beforeSource("    sauce: [x]"),
		"absent and set": beforeSource("    absent: [aws:TagKeys]"),
		"no source":      strings.Replace(oneEntry, "    source: [test]\n", "", 1),
		"no entries":     "entries: []\n",
		"default tags without tag keys": strings.Replace(oneEntry,
			"      aws:TagKeys: *tags\n", "", 1),
		"simulate without arn": beforeSource("    simulate:\n      without: [x]"),
		"simulate on the same arn": beforeSource("    simulate:\n      arn: " +
			"\"arn:{partition}:ec2:{region}:{account}:instance/*\""),
		"old instance_tags field": beforeSource("    instance_tags: true"),
	}
	for name, text := range cases {
		if _, err := permtable.LoadTable(writeTable(t, text)); err == nil {
			t.Errorf("%s: the table must be refused", name)
		}
	}
}

// A required tag joins only the calls that carry the default tags of the provider, and a
// clanker_* tag wins over a required tag with the same key.
func TestRequiredTagsJoinOnlyTheCallsWithTheDefaultTags(t *testing.T) {
	table, err := permtable.LoadTable(writeTable(t, `
entries:
  - layer: 30-data
    roles: [applier]
    resource: aws_db_instance
    phases: [update]
    actions: [rds:AddTagsToResource]
    arn: "arn:{partition}:rds:{region}:{account}:db:clanker-{env}"
    context:
      aws:ResourceTag/clanker_env: ["{env}"]
      aws:RequestTag/clanker_ttl: ["0"]
      aws:TagKeys: [clanker_ttl]
    source: [test]
  - layer: 30-data
    roles: [applier]
    resource: aws_db_instance
    phases: [create]
    actions: [secretsmanager:CreateSecret]
    arn: "arn:{partition}:secretsmanager:{region}:{account}:secret:rds!db-*"
    context:
      aws:ViaAWSService: ["true"]
      aws:RequestTag/aws:rds:primaryDBInstanceArn: ["x"]
      aws:TagKeys: [aws:rds:primaryDBInstanceArn]
    source: [test]
`))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, map[string]string{"team": "test-team-value",
		"clanker_ttl": "must-not-win"})
	if err != nil {
		t.Fatal(err)
	}
	retag := requests[0].Context
	if !reflect.DeepEqual(retag["aws:RequestTag/team"], []string{"test-team-value"}) ||
		!reflect.DeepEqual(retag["aws:RequestTag/clanker_ttl"], []string{"0"}) ||
		!reflect.DeepEqual(retag["aws:TagKeys"], []string{"clanker_ttl", "team"}) {
		t.Errorf("the tag update got %v, want the required tag and clanker_ttl 0", retag)
	}
	if secret := requests[1].Context; secret["aws:RequestTag/team"] != nil ||
		len(secret["aws:TagKeys"]) != 1 {
		t.Errorf("the secret that RDS makes with its own tags got the required tags: %v",
			secret)
	}
}

// The simulator gets the resource and the left-out policies of simulate, resolved.
func TestSimulateResolvesItsPlaceholders(t *testing.T) {
	text := strings.Replace(oneEntry, "    source:", "    simulate:\n      arn: \"*\"\n"+
		"      without: [\"arn:{partition}:iam::{account}:policy/clanker-{env}-scope\"]\n"+
		"    source:", 1)
	table, err := permtable.LoadTable(writeTable(t, text))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &permtable.SimulatedCall{Resource: "*",
		Without: []string{"arn:aws:iam::000000000000:policy/clanker-test-env-scope"}}
	if !reflect.DeepEqual(requests[0].Simulated, want) ||
		requests[0].Resource != "arn:aws:ec2:us-east-1:000000000000:instance/*" {
		t.Errorf("request %+v, simulated %+v; want the call itself and %+v", requests[0],
			requests[0].Simulated, want)
	}
}

// The table of the repository must load and resolve; CI also evaluates it against the
// rendered policies (scripts/verify/aws-permissions-check.sh).
func TestTheTableOfTheRepositoryLoads(t *testing.T) {
	table, err := permtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, map[string]string{"required": "value"})
	if err != nil {
		t.Fatal(err)
	}
	layers := map[string]bool{}
	for _, request := range requests {
		layers[table.Entries[request.Entry].Layer] = true
		if strings.ContainsAny(request.Resource, "{}") {
			t.Errorf("%s keeps a placeholder", request.Resource)
		}
	}
	for _, layer := range permtable.Layers {
		if !layers[layer] {
			t.Errorf("the table has no entry of %s", layer)
		}
	}
}

// taggedCalls maps each action and phases of the table, as "ec2:CreateVpc create", to
// whether its requests carry the required tag cost-center. It fails the test when a request
// has the tag and not its key in aws:TagKeys.
func taggedCalls(t *testing.T, table permtable.Table,
	requests []permtable.Request) map[string]bool {
	t.Helper()
	tagged := map[string]bool{}
	for _, request := range requests {
		key := request.Action + " " + strings.Join(table.Entries[request.Entry].Phases, "/")
		_, has := request.Context["aws:RequestTag/cost-center"]
		if has && !slices.Contains(request.Context["aws:TagKeys"], "cost-center") {
			t.Errorf("%s has the request tag and not the key in aws:TagKeys", key)
		}
		tagged[key] = tagged[key] || has
	}
	return tagged
}

// The required tags must reach the creates that a service control policy refused without
// them, the launch of the nodes and the tag updates of existing resources, and not the
// calls in which a service sends its own tags.
func TestTheRequiredTagsReachTheTaggedCallsOfTheRepositoryTable(t *testing.T) {
	table, err := permtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, map[string]string{"cost-center": "test-value"})
	if err != nil {
		t.Fatal(err)
	}
	tagged := taggedCalls(t, table, requests)
	for _, key := range []string{"ec2:CreateVpc create", "rds:CreateDBInstance create",
		"eks:CreateCluster create", "ec2:RunInstances create", "ec2:CreateTags update",
		"eks:TagResource update", "iam:CreateRole create"} {
		if !tagged[key] {
			t.Errorf("%s does not get the required tags", key)
		}
	}
	for _, key := range []string{"secretsmanager:CreateSecret create",
		"eks:DescribeCluster read", "ec2:DeleteTags update"} {
		if value, found := tagged[key]; !found || value {
			t.Errorf("%s: in the table %v, gets the required tags %v; want an entry without",
				key, found, value)
		}
	}
}

// The table of the repository gives the create of the cluster the cluster ARN, which the
// scope policy of the environment allows, and the simulated form "*" without that policy.
func TestTheTableCreatesTheClusterOnItsARN(t *testing.T) {
	table, err := permtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range requests {
		if request.Action != "eks:CreateCluster" {
			continue
		}
		want := &permtable.SimulatedCall{Resource: "*",
			Without: []string{"arn:aws:iam::000000000000:policy/clanker-test-env-scope"}}
		if request.Resource != "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env" ||
			!reflect.DeepEqual(request.Simulated, want) {
			t.Errorf("eks:CreateCluster on %s, simulated %+v", request.Resource,
				request.Simulated)
		}
		return
	}
	t.Fatal("the table has no eks:CreateCluster")
}

const recordEntry = `
entries:
  - layer: 40-platform
    roles: [applier]
    resource: aws_route53_record
    phases: [create]
    actions: [route53:ChangeResourceRecordSets]
    arn: "arn:{partition}:route53:::hostedzone/{zone_id}"
    context:
      route53:ChangeResourceRecordSetsNormalizedRecordNames: ['\052.{app_domain}']
    source: [test]
`

// The entries of the record of the applications resolve with the zone and the domain, and
// an installation without them leaves them out.
func TestTheEntriesOfTheRecordNeedTheZone(t *testing.T) {
	table, err := permtable.LoadTable(writeTable(t, recordEntry))
	if err != nil {
		t.Fatal(err)
	}
	vars := testVars
	vars.ZoneID, vars.AppDomain = "Z00000000000TEST", "src-test-env.example.test"
	requests, err := table.Requests(vars, nil)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests %+v, %v", requests, err)
	}
	names := requests[0].Context["route53:ChangeResourceRecordSetsNormalizedRecordNames"]
	if requests[0].Resource != "arn:aws:route53:::hostedzone/Z00000000000TEST" ||
		!slices.Equal(names, []string{`\052.src-test-env.example.test`}) {
		t.Errorf("request %+v", requests[0])
	}
	if requests, err := table.Requests(testVars, nil); err != nil || len(requests) != 0 {
		t.Errorf("without a zone: requests %+v, %v; want none", requests, err)
	}
}
