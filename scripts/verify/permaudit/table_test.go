package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var testVars = Vars{Partition: "aws", Account: "000000000000", Region: "us-east-1",
	Env: "test-env"}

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
    instance_tags: true
    context:
      aws:RequestTag/clanker_env: ["{env}"]
      aws:TagKeys: *tags
    source: [test]
`

func TestPlaceholdersResolve(t *testing.T) {
	table, err := LoadTable(writeTable(t, oneEntry))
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

func TestUnknownPlaceholderIsRefused(t *testing.T) {
	table, err := LoadTable(writeTable(t, strings.Replace(oneEntry, "{account}", "{acount}", 1)))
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
	}
	for name, text := range cases {
		if _, err := LoadTable(writeTable(t, text)); err == nil {
			t.Errorf("%s: the table must be refused", name)
		}
	}
}

// The table of the repository must load and resolve; CI also evaluates it against the
// rendered policies (scripts/verify/aws-permissions-check.sh).
func TestTheTableOfTheRepositoryLoads(t *testing.T) {
	table, err := LoadTable(filepath.Join("..", "..", "..", defaultTable))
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
	for _, layer := range Layers {
		if !layers[layer] {
			t.Errorf("the table has no entry of %s", layer)
		}
	}
}
