package policy_test

import (
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/policy"
)

func TestApprovalsWithoutAFileNeedTwoApproversForT3(t *testing.T) {
	var absent policy.Approvals
	for tier, want := range map[string]int{"T0": 0, "T1": 0, "T2": 1, "T3": 2, "": 0} {
		if got := absent.Required(tier); got != want {
			t.Errorf("tier %q: want %d approvers, got %d", tier, want, got)
		}
	}
}

func TestParseApprovalsAcceptsOneAndTwo(t *testing.T) {
	for source, want := range map[string]int{
		`{"t3_approvers": 1}`:       1,
		`{"t3_approvers": 2}`:       2,
		"{\"t3_approvers\": 1}\n\n": 1,
	} {
		approvals, err := policy.ParseApprovals([]byte(source))
		if err != nil {
			t.Errorf("%s: %v", source, err)
			continue
		}
		if got := approvals.Required("T3"); got != want {
			t.Errorf("%s: tier T3 needs %d approvers, want %d", source, got, want)
		}
		if got := approvals.Required("T2"); got != 1 {
			t.Errorf("%s: tier T2 needs %d approvers, want 1", source, got)
		}
		if got := approvals.Required("T1"); got != 0 {
			t.Errorf("%s: tier T1 needs %d approvers, want 0", source, got)
		}
	}
}

// One approver for tier T3 is the setting of a team where one person approves alone. A run
// of a runbook needs the approvers of its tier and at least one.
func TestOnePersonApprovesAloneOnlyWithOneApproverForT3(t *testing.T) {
	var absent policy.Approvals
	for source, alone := range map[string]bool{`{"t3_approvers": 1}`: true,
		`{"t3_approvers": 2}`: false} {
		approvals, err := policy.ParseApprovals([]byte(source))
		if err != nil {
			t.Fatal(err)
		}
		if approvals.OnePersonAlone() != alone {
			t.Errorf("%s: one person alone = %v, want %v", source, !alone, alone)
		}
		want := map[string]int{"T0": 1, "T1": 1, "T2": 1, "T3": approvals.Required("T3")}
		for tier, need := range want {
			if got := approvals.RunApprovers(tier); got != need {
				t.Errorf("%s: a run of tier %s needs %d approvers, want %d", source, tier, got,
					need)
			}
		}
	}
	if absent.OnePersonAlone() {
		t.Error("settings without a file let one person approve alone")
	}
}

func TestParseApprovalsRefusesEverythingElse(t *testing.T) {
	cases := map[string]string{
		`{"t3_approvers": 0}`:                    "t3_approvers = 0",
		`{"t3_approvers": 3}`:                    "t3_approvers = 3",
		`{"t3_approvers": -1}`:                   "t3_approvers = -1",
		`{"t3_approvers": 1.5}`:                  "t3_approvers = 1.5",
		`{"t3_approvers": 1.0}`:                  "t3_approvers = 1.0",
		`{"t3_approvers": 1e0}`:                  "t3_approvers = 1e0",
		`{"t3_approvers": "1"}`:                  "is not a number",
		`{"t3_approvers": null}`:                 "is not a number",
		`{"t3_approvers": [1]}`:                  "is not one JSON object",
		`{"t3_approvers": {"value": 1}}`:         "is not one JSON object",
		`{}`:                                     "is not one JSON object",
		`null`:                                   "is not one JSON object",
		`1`:                                      "is not one JSON object",
		`[1]`:                                    "is not one JSON object",
		`{"t3_approvers": 1, "t2_approvers": 0}`: "is not one JSON object",
		`{"t2_approvers": 0}`:                    "is not one JSON object",
		`{"T3_APPROVERS": 1}`:                    "is not one JSON object",
		`{"t3_approvers": 2, "t3_approvers": 1}`: "is not one JSON object",
		`{"t3_approvers": 1} {"t3_approvers": 2}`: "is not one JSON object",
		`{"t3_approvers": 1} 2`:                   "is not one JSON object",
		`{"t3_approvers": 1`:                      "is not one JSON object",
		``:                                        "is not one JSON object",
		`{"t3_approvers": 1} x`:                   "is not valid",
		`{"t3_approvers" 1}`:                      "is not valid",
		`not JSON`:                                "is not valid",
	}
	for source, want := range cases {
		approvals, err := policy.ParseApprovals([]byte(source))
		if err == nil {
			t.Errorf("%q: want an error, got %d approvers for T3", source,
				approvals.Required("T3"))
			continue
		}
		for _, part := range []string{want, "policy/approvals.json", "1 and 2"} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%q: the error %q does not contain %q", source, err, part)
			}
		}
		if got := approvals.Required("T3"); got != 2 {
			t.Errorf("%q: the value beside the error gives %d approvers for T3, want 2",
				source, got)
		}
	}
}

func TestApprovalsFileWritesASettingsFileThatParses(t *testing.T) {
	for value, want := range map[string]int{"1": 1, "2": 2} {
		content, err := policy.ApprovalsFile(value)
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		if got := string(content); got != `{"t3_approvers": `+value+"}\n" {
			t.Errorf("%s: the file is %q", value, got)
		}
		approvals, err := policy.ParseApprovals(content)
		if err != nil {
			t.Fatalf("%s: the file does not parse: %v", value, err)
		}
		if got := approvals.Required("T3"); got != want {
			t.Errorf("%s: tier T3 needs %d approvers, want %d", value, got, want)
		}
	}
}

func TestApprovalsFileRefusesEveryOtherValue(t *testing.T) {
	for _, value := range []string{"", "0", "3", "-1", "01", " 1", "1 ", "1.0", "one", "1}"} {
		content, err := policy.ApprovalsFile(value)
		if err == nil {
			t.Errorf("%q: want an error, got the file %q", value, content)
			continue
		}
		if !strings.Contains(err.Error(), "1 and 2") || !strings.Contains(err.Error(), "T3") {
			t.Errorf("%q: the error %q does not name tier T3 and the values 1 and 2", value,
				err)
		}
	}
}
