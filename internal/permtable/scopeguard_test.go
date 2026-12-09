package permtable_test

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// formUnreliable are the services whose calls AWS authorizes on ARNs that the Service
// Authorization Reference does not give. EKS checked the add-on calls on path ARNs
// (aws/containers-roadmap#1172, #300), and the live platform update of WI-0019 was refused
// at eks:UpdateClusterConfig on such a form, after a rehearsal that passed on the cluster
// ARN. Add a service here when a live call shows the same for it.
var formUnreliable = []string{"eks"}

// scopeDir is the module with the scope policies of the agent roles.
var scopeDir = filepath.Join("..", "..", "platform", "modules", "aws", "agent-identities")

// workloadDocuments are the policy documents of the module whose policies the roles of
// 20-cluster have: the boundary and their scope. The agent roles have each other document.
var workloadDocuments = []string{"boundary", "scope_workload"}

// ofAgentRoles tells whether the agent roles have the policy of a document of the module.
func ofAgentRoles(document string) bool { return document != "scope_workload" }

// ofWorkloadRoles tells whether the roles of 20-cluster have the policy of a document.
func ofWorkloadRoles(document string) bool { return slices.Contains(workloadDocuments, document) }

// notResourceDenies returns the action patterns of each Deny statement with a not_resources
// list in the configuration of a directory, in the policy documents that keep tells: such a
// statement refuses every call on a resource that it does not list.
func notResourceDenies(t *testing.T, dir string, keep func(document string) bool) []string {
	t.Helper()
	return denyActions(t, dir, keep, true)
}

// denyActions returns the action patterns of the Deny statements in the configuration of a
// directory, in the policy documents that keep tells. With onlyNotResources, it returns only
// those of the statements with a not_resources list.
func denyActions(t *testing.T, dir string, keep func(document string) bool,
	onlyNotResources bool) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.tf"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no configuration in %s: %v", dir, err)
	}
	var patterns []string
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		parsed, diags := hclsyntax.ParseConfig(text, file, hcl.InitialPos)
		if diags.HasErrors() {
			t.Fatalf("read %s: %s", file, diags)
		}
		for _, block := range parsed.Body.(*hclsyntax.Body).Blocks {
			if isPolicyDocument(block) && !keep(block.Labels[1]) {
				continue
			}
			patterns = append(patterns, denyPatterns(t, block.Body, onlyNotResources)...)
		}
	}
	return patterns
}

func isPolicyDocument(block *hclsyntax.Block) bool {
	return block.Type == "data" && len(block.Labels) == 2 &&
		block.Labels[0] == "aws_iam_policy_document"
}

// denyPatterns collects the actions of the Deny statements of the body and of its blocks.
func denyPatterns(t *testing.T, body *hclsyntax.Body, onlyNotResources bool) []string {
	t.Helper()
	var patterns []string
	for _, block := range body.Blocks {
		patterns = append(patterns, denyPatterns(t, block.Body, onlyNotResources)...)
		_, notResources := block.Body.Attributes["not_resources"]
		effect, hasEffect := block.Body.Attributes["effect"]
		if block.Type != "statement" || (onlyNotResources && !notResources) || !hasEffect {
			continue
		}
		if value, _ := effect.Expr.Value(nil); !value.RawEquals(cty.StringVal("Deny")) {
			continue
		}
		actions, diags := block.Body.Attributes["actions"].Expr.Value(nil)
		if diags.HasErrors() {
			t.Fatalf("%s: the actions of a Deny statement are not literal: %s",
				block.Range(), diags)
		}
		for _, action := range actions.AsValueSlice() {
			patterns = append(patterns, action.AsString())
		}
	}
	return patterns
}

// matchesAny tells whether an IAM action matches a pattern with * wildcards, ignoring case.
func matchesAny(action string, patterns []string) bool {
	for _, pattern := range patterns {
		if ok, _ := path.Match(strings.ToLower(pattern), strings.ToLower(action)); ok {
			return true
		}
	}
	return false
}

// seenLiveSource tells whether the sources of an entry say that a live call showed its form.
func seenLiveSource(sources []string) bool {
	return slices.ContainsFunc(sources, func(source string) bool {
		return strings.HasPrefix(source, "seen live")
	})
}

// unverifiedForms returns each entry that has an action of a service of formUnreliable
// which a Deny with not_resources refuses on every other ARN, and that neither a live call
// showed nor says that its form is a guess.
func unverifiedForms(table permtable.Table, denied []string) []string {
	var problems []string
	for _, entry := range table.Entries {
		if seenLiveSource(entry.Source) || entry.Form == permtable.FormGuessed {
			continue
		}
		for _, action := range entry.Actions {
			service, _, _ := strings.Cut(action, ":")
			if slices.Contains(formUnreliable, service) && matchesAny(action, denied) {
				problems = append(problems, entry.Title()+" "+action+" "+entry.ARN)
			}
		}
	}
	return problems
}

// The scope policy refuses an EKS call on each ARN that it does not list, so the ARN on
// which AWS tests the call decides it. The reference gives the cluster ARN for calls that
// EKS tests on a path ARN, and the rehearsal then passes a call that the apply fails. Each
// entry of such a call must show its form: a live call (source "seen live"), or form:
// guessed, which the rehearsal reports as not rehearsed in full.
func TestEachEntryOfACallThatTheScopeRefusesOnOtherARNsShowsHowItsFormIsKnown(t *testing.T) {
	denied := notResourceDenies(t, scopeDir, ofAgentRoles)
	if !matchesAny("eks:UpdateClusterConfig", denied) || !matchesAny("eks:CreateAddon", denied) {
		t.Fatalf("the scope policies' Deny with not_resources has %v; it must refuse eks:Update*"+
			" and eks:Create*, or this guard reads the wrong statements", denied)
	}
	table, err := permtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range unverifiedForms(table, denied) {
		t.Errorf("%s: the scope policy refuses this call on any ARN that it does not list; "+
			"add the source \"seen live #N\" if a live call showed the form, or form: guessed",
			problem)
	}
}

func TestAnEntryWithAnUnverifiedEKSFormFailsTheGuard(t *testing.T) {
	const text = `
entries:
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [update]
    actions: [eks:UpdateClusterConfig, ec2:DescribeVpcs]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [SAR eks UpdateClusterConfig]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [read]
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [SAR eks DescribeCluster]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_addon
    phases: [create]
    actions: [eks:CreateAddon]
    arn: "arn:{partition}:eks:{region}:{account}:/createaddon"
    form: guessed
    source: [doc test]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_node_group
    phases: [create]
    actions: [eks:CreateNodegroup]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: ["seen live #1"]
`
	table, err := permtable.Parse([]byte(text), "test")
	if err != nil {
		t.Fatal(err)
	}
	problems := unverifiedForms(table, []string{"eks:Update*", "eks:Create*"})
	if len(problems) != 1 || !strings.Contains(problems[0], "eks:UpdateClusterConfig") {
		t.Fatalf("problems %q; want only eks:UpdateClusterConfig: DescribeCluster is not refused "+
			"by the statement, the add-on is a declared guess, the node group was seen live",
			problems)
	}
}

func TestTheFormOfAnEntryIsEmptyOrGuessed(t *testing.T) {
	const text = `
entries:
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [update]
    actions: [eks:UpdateClusterConfig]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    form: sure
    source: [test]
`
	if _, err := permtable.Parse([]byte(text), "test"); err == nil ||
		!strings.Contains(err.Error(), `form must be empty or "guessed"`) {
		t.Fatalf("error %v; want the form refused", err)
	}
}
