package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/planfacts"
)

// planWithFacts gives the saved plan of a work item the facts of a real plan of OpenTofu,
// from the fixtures of package planfacts.
func planWithFacts(t *testing.T, o *Orchestrator, id, fixture string) {
	t.Helper()
	raw, err := os.ReadFile("../planfacts/testdata/plans/" + fixture + ".json")
	if err != nil {
		t.Fatal(err)
	}
	facts, err := planfacts.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.DB.Exec(`UPDATE plans SET facts = $1 WHERE work_item = $2`,
		string(encoded), id); err != nil {
		t.Fatal(err)
	}
}

func requestedDestroys(t *testing.T, o *Orchestrator) []string {
	t.Helper()
	data := eventData(t, o, "approval.requested")
	value, found := data["destroys"]
	if !found {
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("destroys of the request is %T, want a list", value)
	}
	lines := []string{}
	for _, item := range list {
		line, _ := item.(string)
		lines = append(lines, line)
	}
	return lines
}

func TestTheRequestForApprovalNamesWhatThePlansDestroyOrReplace(t *testing.T) {
	for _, again := range []bool{false, true} {
		o := approvalOrchestrator(t, noSettingsFile)
		wi := tieredItem(t, o, "WI-0001", "T3", StatePlanned)
		planWithFacts(t, o, "WI-0001", "every-action")
		if _, err := o.requestApproval(context.Background(), wi, again); err != nil {
			t.Fatal(err)
		}
		want := []string{"destroy terraform_data.destroyed in 30-data",
			"replace terraform_data.replaced in 30-data",
			"replace terraform_data.replaced_first in 30-data"}
		if got := requestedDestroys(t, o); !slices.Equal(got, want) {
			t.Errorf("again %v: destroys %q, want %q", again, got, want)
		}
	}
}

// Issue 172 was a plan that only destroys.
func TestTheRequestForApprovalNamesAPlanThatOnlyDestroys(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	wi := tieredItem(t, o, "WI-0001", "T3", StatePlanned)
	planWithFacts(t, o, "WI-0001", "destroy-only")
	if _, err := o.requestApproval(context.Background(), wi, false); err != nil {
		t.Fatal(err)
	}
	want := []string{"destroy terraform_data.destroyed in 30-data"}
	if got := requestedDestroys(t, o); !slices.Equal(got, want) {
		t.Errorf("destroys %q, want %q", got, want)
	}
}

func TestARequestForPlansThatDestroyNothingHasNoDestroys(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	wi := tieredItem(t, o, "WI-0001", "T3", StatePlanned)
	if _, err := o.requestApproval(context.Background(), wi, false); err != nil {
		t.Fatal(err)
	}
	if got := requestedDestroys(t, o); got != nil {
		t.Errorf("destroys %q, want no field", got)
	}
}
