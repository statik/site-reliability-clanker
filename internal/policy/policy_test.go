package policy

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/rego"
)

// realRules reads the rules of the repository, test files too, as the forge gives them.
func realRules(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("../../runbooks/policy/*.rego")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no rules found: %v", err)
	}
	modules := map[string]string{}
	for _, path := range paths {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		modules["policy/"+filepath.Base(path)] = string(source)
	}
	return modules
}

func change(resourceType string, actions ...string) string {
	return `{"address":"` + resourceType + `.x","type":"` + resourceType +
		`","change":{"actions":["` + strings.Join(actions, `","`) + `"]}}`
}

func TestEvaluateGivesTheTierOfTheRealRules(t *testing.T) {
	cases := []struct {
		name, kind, layer, changes string
		tier, rule                 string
		createOnly                 bool
	}{
		{"nothing changes", "drift", "50-app", ``, "T0", "no-changes", true},
		{"an application release", "app-upgrade", "50-app", change("helm_release", "update"),
			"T2", "normal-change", false},
		{"a stateful resource is replaced", "change", "30-data",
			change("kubernetes_stateful_set_v1", "delete", "create"), "T3", "stateful-destroy", false},
		{"a cloud database is destroyed", "change", "30-data", change("aws_db_instance", "delete"),
			"T3", "stateful-destroy", false},
		{"only new resources", "change", "50-app", change("helm_release", "create"),
			"T2", "normal-change", true},
	}
	rules := realRules(t)
	for _, c := range cases {
		got, err := Evaluate(context.Background(), Input{Kind: c.kind, Layer: c.layer,
			Env: "test-env", PlanJSON: []byte(`{"resource_changes":[` + c.changes + `]}`),
			Modules: rules})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Tier != c.tier || got.Rule != c.rule || got.CreateOnly != c.createOnly {
			t.Errorf("%s: got tier %s rule %s create_only %v, want %s %s %v", c.name, got.Tier,
				got.Rule, got.CreateOnly, c.tier, c.rule, c.createOnly)
		}
		if len(got.Reasons) == 0 {
			t.Errorf("%s: the decision has no reason", c.name)
		}
		if got.Refused() {
			t.Errorf("%s: the plan guard refused the plan: %v", c.name, got.Refusals)
		}
	}
}

// The plans of package planfacts are real output of OpenTofu. A plan that destroys or
// replaces is a change, never the tier T0 of a plan that changes nothing, and it is outside
// the create-only envelope. The tier rules do not count a forget as a change, but it is
// outside the envelope too; planfacts.Parse refuses such a plan before the policy runs.
func TestEvaluateTreatsEachDestroyOfARealPlanAsAChange(t *testing.T) {
	cases := map[string]struct {
		tier, rule string
	}{
		"every-action": {"T2", "normal-change"},
		"destroy-only": {"T2", "normal-change"},
		"forget":       {"T0", "no-changes"},
	}
	rules := realRules(t)
	for fixture, want := range cases {
		raw, err := os.ReadFile("../planfacts/testdata/plans/" + fixture + ".json")
		if err != nil {
			t.Fatal(err)
		}
		got, err := Evaluate(context.Background(), Input{Kind: "change", Layer: "50-app",
			Env: "test-env", PlanJSON: raw, Modules: rules})
		if err != nil {
			t.Fatalf("%s: %v", fixture, err)
		}
		if got.Tier != want.tier || got.Rule != want.rule || got.CreateOnly {
			t.Errorf("%s: tier %s, rule %s, create_only %v; want %s, %s, false", fixture,
				got.Tier, got.Rule, got.CreateOnly, want.tier, want.rule)
		}
	}
}

func TestEvaluateGivesTheRefusalsOfThePlanGuard(t *testing.T) {
	foreign := `{"address":"aws_vpc.shared","type":"aws_vpc","change":{"actions":["delete"],` +
		`"before":{"tags":{"team":"other"},"tags_all":{"team":"other"}},"after":null}}`
	imported := `{"address":"aws_s3_bucket.adopted","type":"aws_s3_bucket","change":` +
		`{"actions":["no-op"],"importing":{"id":"an-invented-bucket"}}}`
	got, err := Evaluate(context.Background(), Input{Kind: "change", Layer: "10-network",
		Env: "test-env", Modules: realRules(t),
		PlanJSON: []byte(`{"resource_changes":[` + foreign + `,` + imported + `]}`)})
	if err != nil {
		t.Fatal(err)
	}
	// The refusals come in the order of their addresses.
	want := []Refusal{
		{Rule: "import", Address: "aws_s3_bucket.adopted", Text: "aws_s3_bucket.adopted: the " +
			"plan imports an existing resource. The core creates what it manages and never " +
			"imports"},
		{Rule: "foreign-change", Address: "aws_vpc.shared", Text: "aws_vpc.shared: the plan " +
			"destroys a resource whose tags do not include clanker_env=test-env. This " +
			"environment did not create it"},
	}
	if !got.Refused() || !reflect.DeepEqual(got.Refusals, want) {
		t.Errorf("refusals = %+v, want %+v", got.Refusals, want)
	}
	if got.Tier != "T3" {
		t.Errorf("tier = %s; the plan guard does not change the tier", got.Tier)
	}
	if texts := got.RefusalTexts(); len(texts) != 2 || texts[1] != want[1].Text {
		t.Errorf("texts = %q", texts)
	}
}

func TestEvaluateFailsClearlyOnBadInput(t *testing.T) {
	good := []byte(`{"resource_changes":[]}`)
	rules := realRules(t)
	withoutGuard := map[string]string{"policy/tier.rego": rules["policy/tier.rego"]}
	cases := map[string]struct {
		in   Input
		want string
	}{
		"plan is not JSON": {Input{Env: "e", PlanJSON: []byte("{"), Modules: rules},
			"decode plan JSON"},
		"no policy file": {Input{Env: "e", PlanJSON: good, Modules: map[string]string{}},
			"has no Rego file"},
		"only a test file": {Input{Env: "e", PlanJSON: good,
			Modules: map[string]string{"policy/tier_test.rego": "package x\n"}}, "has no Rego file"},
		"a file that is not Rego": {Input{Env: "e", PlanJSON: good,
			Modules: map[string]string{"policy/README.md": "notes"}}, "has no Rego file"},
		"policy does not parse": {Input{Env: "e", PlanJSON: good,
			Modules: map[string]string{"policy/tier.rego": "package clanker.tier\nthis is not rego"}},
			"evaluate the policies"},
		"policy has no tier": {Input{Env: "e", PlanJSON: good, Layer: "50-app",
			Modules: map[string]string{"policy/other.rego": "package other\n"}}, "gave no decision"},
		"policy has no plan guard": {Input{Env: "e", PlanJSON: good, Layer: "50-app",
			Modules: withoutGuard}, "the plan guard (package clanker.guard)"},
		"no environment": {Input{PlanJSON: good, Layer: "50-app", Modules: rules},
			"has no environment name"},
	}
	for name, c := range cases {
		_, err := Evaluate(context.Background(), c.in)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want one that contains %q", name, err, c.want)
		}
	}
}

// settingsTier is the tier that the real rules give a change of the approval settings.
func settingsTier(t *testing.T, before, after map[string]any) string {
	t.Helper()
	options := append(ruleModules(realRules(t)), rego.Query("data.clanker.tier.decision.tier"),
		rego.Input(map[string]any{"kind": "approval-settings",
			"approvals": map[string]any{"before": before, "after": after}}))
	results, err := rego.New(options...).Eval(context.Background())
	if err != nil || len(results) == 0 {
		t.Fatalf("no tier for a change of the approval settings: %v", err)
	}
	tier, _ := results[0].Expressions[0].Value.(string)
	return tier
}

// The tier rules and ParseApprovals give a file without mcp_approve_tiers the same list: a
// change from that list to no key, and back, does not widen it.
func TestTheTierRulesHaveTheDefaultOfMCPApprovals(t *testing.T) {
	named := map[string]any{"t3_approvers": 2, "mcp_approve_tiers": defaultMCPTiers}
	unnamed := map[string]any{"t3_approvers": 2}
	if got := settingsTier(t, named, unnamed); got != "T2" {
		t.Errorf("from %v to no key: tier %s, want T2", defaultMCPTiers, got)
	}
	if got := settingsTier(t, unnamed, named); got != "T2" {
		t.Errorf("from no key to %v: tier %s, want T2", defaultMCPTiers, got)
	}
	none := map[string]any{"t3_approvers": 2, "mcp_approve_tiers": []string{}}
	if got := settingsTier(t, none, unnamed); got != "T3" {
		t.Errorf("from no tier to no key: tier %s, want T3", got)
	}
}

// The tier rules and Approvals give a repository without the settings file the same number
// of approvers of tier T3, two: a change to one lowers it, a change to two does not.
func TestTheTierRulesHaveTheDefaultNumberOfT3Approvers(t *testing.T) {
	if got := (Approvals{}).Required("T3"); got != 2 {
		t.Fatalf("a repository without the file needs %d approvers of tier T3, want 2", got)
	}
	if got := settingsTier(t, map[string]any{}, map[string]any{"t3_approvers": 1}); got != "T3" {
		t.Errorf("from no file to one approver: tier %s, want T3", got)
	}
	if got := settingsTier(t, map[string]any{}, map[string]any{"t3_approvers": 2}); got != "T2" {
		t.Errorf("from no file to two approvers: tier %s, want T2", got)
	}
}
