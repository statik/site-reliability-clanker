package main

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/policy"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

func settingOf(value string) func(string) string {
	return func(name string) string {
		if name == t3ApproversEnv {
			return value
		}
		return ""
	}
}

func TestTheChoiceOfTheWizardComesBeforeTheSetting(t *testing.T) {
	for _, c := range []struct{ chosen, setting, want string }{
		{"", "", ""}, {"", "1", "1"}, {"", "2", "2"}, {"1", "", "1"}, {"2", "1", "2"},
		{"1", "2", "1"},
	} {
		seed, err := approvalsSetting(c.chosen, settingOf(c.setting))
		if err != nil {
			t.Fatalf("chosen %q, setting %q: %v", c.chosen, c.setting, err)
		}
		if seed.t3Approvers != c.want {
			t.Errorf("chosen %q, setting %q: %q approvers, want %q", c.chosen, c.setting,
				seed.t3Approvers, c.want)
		}
		if c.want == "" && seed.file != nil {
			t.Errorf("no number, and still the file %q", seed.file)
		}
	}
}

func TestASettingThatIsNot1Or2StopsTheStart(t *testing.T) {
	for _, value := range []string{"0", "3", "x", " 1", "1.0", "-1"} {
		_, err := approvalsSetting("", settingOf(value))
		if err == nil {
			t.Errorf("%q: the start goes on", value)
			continue
		}
		for _, part := range []string{t3ApproversEnv, "1 and 2", policy.ApprovalsPath} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%q: the error %q does not contain %q", value, err, part)
			}
		}
	}
	if _, err := approvalsSetting("3", settingOf("")); err == nil ||
		!strings.Contains(err.Error(), "wizard") {
		t.Errorf("a choice of 3 in the wizard: %v", err)
	}
}

// firstStart seeds the forge of a new control plane from this checkout, as `clanker up`
// does with the setting.
func firstStart(t *testing.T, db *sql.DB, setting string) *forge.Forge {
	t.Helper()
	source := os.DirFS(packtest.Root(t))
	app, err := loadPack(source, "")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := approvalsSetting("", settingOf(setting))
	if err != nil {
		t.Fatal(err)
	}
	f := forge.New(db)
	if err := seedForge(f, source, app, seed); err != nil {
		t.Fatal(err)
	}
	return f
}

func t3Required(t *testing.T, f *forge.Forge) int {
	t.Helper()
	approvals, err := orchestrator.ApprovalSettings(f)
	if err != nil {
		t.Fatal(err)
	}
	return approvals.Required("T3")
}

func TestTheFirstStartWritesTheSettingIntoTheRunbooksRepository(t *testing.T) {
	for setting, want := range map[string]int{"": 2, "1": 1, "2": 2} {
		f := firstStart(t, storetest.Open(t), setting)
		if got := t3Required(t, f); got != want {
			t.Errorf("setting %q: tier T3 needs %d approvers, want %d", setting, got, want)
		}
		// The other files of the directory are there as before.
		for _, path := range []string{"policy/tier.rego", "notifications/routes.json",
			"jobs/restart-component.json"} {
			if _, err := f.ReadFile(orchestrator.RunbooksRepo, "main", path); err != nil {
				t.Errorf("setting %q: the runbooks repository has no %s: %v", setting, path,
					err)
			}
		}
	}
}

func TestALaterStartDoesNotChangeTheNumberOfTheRepository(t *testing.T) {
	db := storetest.Open(t)
	firstStart(t, db, "1")
	for _, setting := range []string{"2", ""} {
		if got := t3Required(t, firstStart(t, db, setting)); got != 1 {
			t.Errorf("a later start with the setting %q: tier T3 needs %d approvers, want "+
				"the 1 of the first start", setting, got)
		}
	}
}

// approvalCore is the orchestrator and the broker of a control plane after its first start
// with the setting, with the demo users and a tier T3 work item that waits for approval.
// Its plan changes nothing, so the apply after the approval ends at once.
func approvalCore(t *testing.T, setting string) *orchestrator.Orchestrator {
	t.Helper()
	db := storetest.Open(t)
	f := firstStart(t, db, setting)
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := broker.New(db, fixedClock{}, key, nil,
		func() (policy.Approvals, error) { return orchestrator.ApprovalSettings(f) })
	if err != nil {
		t.Fatal(err)
	}
	if err := seedUsers(db, demoUsers); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO work_items (id, title, kind, env, layers, state, tier,
		commit_sha, created_at, updated_at) VALUES ('WI-0001', 'Replace the database',
		'manual', 'local', '["30-data"]', $1, 'T3', 'c0ffee', 'then', 'then')`,
		orchestrator.StateAwaitingApproval); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plans (work_item, layer, commit_sha, plan_sha256, plan,
		plan_json, created_at) VALUES ('WI-0001', '30-data', 'c0ffee', 'plan', '', '{}',
		'then')`); err != nil {
		t.Fatal(err)
	}
	o := &orchestrator.Orchestrator{DB: db, Audit: audit.New(db, fixedClock{}), Forge: f,
		Broker: b, Clock: fixedClock{}}
	t.Cleanup(o.WaitForApplies)
	return o
}

func approveAs(t *testing.T, o *orchestrator.Orchestrator, user string) string {
	t.Helper()
	wi, err := o.Decide(context.Background(), "WI-0001",
		orchestrator.Decision{User: user, Decision: "approve"})
	if err != nil {
		t.Fatalf("%s approves: %v", user, err)
	}
	return wi.State
}

func TestACoreStartedWithOneApproverAppliesAT3ChangeAfterOneApproval(t *testing.T) {
	o := approvalCore(t, "1")
	if state := approveAs(t, o, "alice"); state != orchestrator.StateApproved {
		t.Fatalf("state after one approval = %s, want %s", state, orchestrator.StateApproved)
	}
}

func TestACoreStartedWithTwoApproversStillNeedsASecondPerson(t *testing.T) {
	for _, setting := range []string{"2", ""} {
		o := approvalCore(t, setting)
		if state := approveAs(t, o, "alice"); state != orchestrator.StateAwaitingApproval {
			t.Errorf("setting %q: state after one approval = %s, want %s", setting, state,
				orchestrator.StateAwaitingApproval)
		}
		if state := approveAs(t, o, "bob"); state != orchestrator.StateApproved {
			t.Errorf("setting %q: state after the second approver = %s, want %s", setting,
				state, orchestrator.StateApproved)
		}
	}
}
