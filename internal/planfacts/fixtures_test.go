package planfacts_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/planfacts"
)

// The plans in testdata/plans are real output of `tofu show -json`, written by
// testdata/generate.sh. testdata/facts.json holds the facts that Parse reads from them. The
// test of the approval page of the dashboard renders those facts, so the dashboard and Parse
// must agree on the name of each action.
var update = flag.Bool("update", false, "write testdata/facts.json from the plan fixtures")

const goldenFacts = "testdata/facts.json"

// goldenPlans are the fixtures whose facts are in goldenFacts.
var goldenPlans = []string{"every-action", "destroy-only"}

func readPlan(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "plans", name+".json"))
	if err != nil {
		t.Fatalf("read the plan fixture %s: %v; testdata/generate.sh writes it", name, err)
	}
	return raw
}

func parsePlan(t *testing.T, name string) planfacts.Facts {
	t.Helper()
	facts, err := planfacts.Parse(readPlan(t, name))
	if err != nil {
		t.Fatalf("parse the plan fixture %s: %v", name, err)
	}
	return facts
}

// rawActions returns the list of actions of each resource and output of a plan fixture, as
// OpenTofu wrote them.
func rawActions(t *testing.T, name string) map[string]string {
	t.Helper()
	var plan struct {
		ResourceChanges []struct {
			Address string `json:"address"`
			Change  struct {
				Actions []string `json:"actions"`
			} `json:"change"`
		} `json:"resource_changes"`
		OutputChanges map[string]struct {
			Actions []string `json:"actions"`
		} `json:"output_changes"`
	}
	if err := json.Unmarshal(readPlan(t, name), &plan); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, rc := range plan.ResourceChanges {
		got[rc.Address] = strings.Join(rc.Change.Actions, ",")
	}
	for output, oc := range plan.OutputChanges {
		got["output."+output] = strings.Join(oc.Actions, ",")
	}
	return got
}

func TestTheFixtureHoldsEveryActionOfOpenTofu(t *testing.T) {
	want := map[string]string{
		"terraform_data.created":           "create",
		"terraform_data.changed":           "update",
		"terraform_data.replaced":          "delete,create",
		"terraform_data.replaced_first":    "create,delete",
		"terraform_data.destroyed":         "delete",
		"terraform_data.kept":              "no-op",
		"data.terraform_remote_state.read": "read",
		"output.added":                     "create",
		"output.changed":                   "update",
		"output.removed":                   "delete",
		"output.kept":                      "no-op",
	}
	got := rawActions(t, "every-action")
	if len(got) != len(want) {
		t.Errorf("the fixture has %d changes, want %d: %v", len(got), len(want), got)
	}
	for address, actions := range want {
		if got[address] != actions {
			t.Errorf("%s has the actions [%s] in the fixture, want [%s]; run "+
				"testdata/generate.sh", address, got[address], actions)
		}
	}
}

func TestParseNamesEachActionOfARealPlan(t *testing.T) {
	facts := parsePlan(t, "every-action")
	want := map[string]planfacts.Action{
		"terraform_data.created":        planfacts.Create,
		"terraform_data.changed":        planfacts.Update,
		"terraform_data.replaced":       planfacts.Replace,
		"terraform_data.replaced_first": planfacts.Replace,
		"terraform_data.destroyed":      planfacts.Destroy,
	}
	got := map[string]planfacts.Action{}
	for _, change := range facts.Resources {
		got[change.Address] = change.Action
	}
	if len(got) != len(want) {
		t.Errorf("want only the changed resources, without the read and the no-op; got %v",
			got)
	}
	for address, action := range want {
		if got[address] != action {
			t.Errorf("%s: action %q, want %q", address, got[address], action)
		}
	}
}

func TestParseCountsEachActionOfARealPlan(t *testing.T) {
	facts := parsePlan(t, "every-action")
	if facts.Add != 1 || facts.Change != 1 || facts.Destroy != 1 || facts.Replace != 2 {
		t.Errorf("counts %d add, %d change, %d destroy, %d replace; want 1, 1, 1, 2",
			facts.Add, facts.Change, facts.Destroy, facts.Replace)
	}
	if !slices.Equal(facts.Outputs, []string{"added", "changed", "removed"}) {
		t.Errorf("outputs %q, want the created, the updated and the removed output",
			facts.Outputs)
	}
}

func TestDestructiveListsEachDestroyAndEachReplacement(t *testing.T) {
	addresses := []string{}
	for _, change := range parsePlan(t, "every-action").Destructive() {
		addresses = append(addresses, change.Address)
	}
	want := []string{"terraform_data.destroyed", "terraform_data.replaced",
		"terraform_data.replaced_first"}
	if !slices.Equal(addresses, want) {
		t.Errorf("destructive %q, want %q", addresses, want)
	}
}

// Issue 172: the approval page said that nothing is destroyed for a plan that only destroys.
func TestParseShowsAPlanThatOnlyDestroys(t *testing.T) {
	facts := parsePlan(t, "destroy-only")
	if facts.Destroy != 1 || facts.Add+facts.Change+facts.Replace != 0 || !facts.HasChanges() {
		t.Errorf("want one destroy and no other change, got %+v", facts)
	}
	destructive := facts.Destructive()
	if len(destructive) != 1 || destructive[0].Address != "terraform_data.destroyed" ||
		destructive[0].Action != planfacts.Destroy {
		t.Errorf("destructive %+v, want terraform_data.destroyed with the action destroy",
			destructive)
	}
}

func TestParseRefusesAnActionThatTheCoreDoesNotKnow(t *testing.T) {
	_, err := planfacts.Parse(readPlan(t, "forget"))
	if err == nil {
		t.Fatal("a plan that forgets a resource must be an error, not a plan without changes")
	}
	for _, part := range []string{"terraform_data.forgotten", "[forget]"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the error %q does not name %s", err, part)
		}
	}
	output := `{"output_changes":{"url":{"actions":["forget"]}}}`
	if _, err := planfacts.Parse([]byte(output)); err == nil ||
		!strings.Contains(err.Error(), "output url") {
		t.Errorf("an output with an unknown action: got %v, want an error that names it", err)
	}
}

func TestClassifyKnowsEachListOfActions(t *testing.T) {
	known := map[string]planfacts.Action{
		"create": planfacts.Create, "update": planfacts.Update,
		"delete,create": planfacts.Replace, "create,delete": planfacts.Replace,
		"delete": planfacts.Destroy, "read": planfacts.Read, "no-op": planfacts.NoOp,
	}
	for list, want := range known {
		got, err := planfacts.Classify(strings.Split(list, ","))
		if err != nil || got != want {
			t.Errorf("Classify([%s]) = %q, %v; want %q", list, got, err, want)
		}
	}
	for _, list := range [][]string{{"forget"}, {"forget", "create"}, {}, {"delete", "delete"},
		{"Delete"}} {
		if got, err := planfacts.Classify(list); err == nil {
			t.Errorf("Classify(%q) = %q; want an error", list, got)
		}
	}
}

func TestFactsOfThePlanFixturesMatchTheGoldenFile(t *testing.T) {
	all := map[string]planfacts.Facts{}
	for _, name := range goldenPlans {
		all[name] = parsePlan(t, name)
	}
	got, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile(goldenFacts, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenFacts)
	if err != nil {
		t.Fatalf("read %s: %v; run go test with -update to write it", goldenFacts, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the facts of the fixtures differ from %s; the dashboard test reads that "+
			"file. Run go test with -update and check the diff.\ngot:\n%s", goldenFacts, got)
	}
}
