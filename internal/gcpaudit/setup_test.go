package gcpaudit_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	crm "google.golang.org/api/cloudresourcemanager/v3"
	iam "google.golang.org/api/iam/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpaudit"
	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

const window = `request.time >= timestamp("2026-01-01T00:00:00Z")`

// rendered is what the module plans for the project: a planner, an applier that acts as the
// node account, and a binding on the state bucket.
func rendered() gcppermtable.Rendered {
	return gcppermtable.Rendered{
		Accounts: map[string]string{"planner": "clanker-planner",
			"applier-20-cluster": "clanker-applier-20-cluster", "node": "clanker-node"},
		Bindings: []gcppermtable.Binding{
			{Identity: "planner", Role: "roles/compute.viewer",
				Level: gcppermtable.LevelProject, Target: project},
			{Identity: "applier-20-cluster", Role: "roles/container.admin",
				Level: gcppermtable.LevelProject, Target: project, Condition: window},
			{Identity: "applier-20-cluster", Role: "roles/iam.serviceAccountUser",
				Level: gcppermtable.LevelServiceAccount, Target: "node", Condition: window},
			{Identity: "planner", Role: "roles/storage.objectViewer",
				Level: gcppermtable.LevelBucket, Target: "state"},
		}}
}

func plan(t *testing.T) gcpaudit.Plan {
	t.Helper()
	made, err := gcpaudit.PlanFrom(rendered(), project)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

// changes are the calls that change the project.
var changes = []string{"iam.projects.serviceAccounts.create",
	"iam.projects.serviceAccounts.delete", "iam.projects.serviceAccounts.setIamPolicy",
	"cloudresourcemanager.projects.setIamPolicy"}

func changed(p *gcptest.Project) int {
	count := 0
	for _, method := range changes {
		count += len(p.Calls(method))
	}
	return count
}

func TestSetupWithoutConfirmationChangesNothing(t *testing.T) {
	p := &gcptest.Project{}
	s := services(t, p)
	if err := gcpaudit.Setup(t.Context(), s, plan(t), false); !errors.Is(err,
		gcpaudit.ErrNotConfirmed) {
		t.Fatalf("got %v", err)
	}
	if err := gcpaudit.Teardown(t.Context(), s, plan(t), false); !errors.Is(err,
		gcpaudit.ErrNotConfirmed) {
		t.Fatalf("got %v", err)
	}
	if n := changed(p); n != 0 {
		t.Errorf("%d calls changed the project", n)
	}
}

func TestSetupMakesTheAccountsAndBindingsAndTeardownRemovesThem(t *testing.T) {
	p := &gcptest.Project{}
	s := services(t, p)
	made := plan(t)
	if err := gcpaudit.Setup(t.Context(), s, made, true); err != nil {
		t.Fatal(err)
	}
	if err := gcpaudit.Setup(t.Context(), s, made, true); err != nil {
		t.Fatalf("a second setup reuses the accounts: %v", err)
	}
	checkAccounts(t, p.Audit)
	checkProjectPolicy(t, p.Audit)
	node := "clanker-node@" + project + ".iam.gserviceaccount.com"
	if policy := p.Audit.AccountPolicies[node]; policy == nil || len(policy.Bindings) == 0 {
		t.Errorf("the applier must act as the node account: %v", p.Audit.AccountPolicies)
	}
	if err := gcpaudit.Teardown(t.Context(), s, made, true); err != nil {
		t.Fatal(err)
	}
	if len(p.Audit.Accounts) != 0 || len(p.Audit.Policy.Bindings) != 0 {
		t.Errorf("left after the teardown: %v %v", p.Audit.Accounts, p.Audit.Policy.Bindings)
	}
}

// checkAccounts checks that the setup made the three accounts with the marker.
func checkAccounts(t *testing.T, audit *gcptest.Audit) {
	t.Helper()
	if len(audit.Accounts) != 3 {
		t.Fatalf("accounts: %v", audit.Accounts)
	}
	for _, account := range audit.Accounts {
		if account.Description != gcpaudit.Marker {
			t.Errorf("%s has no marker", account.Email)
		}
	}
}

// checkProjectPolicy checks that the policy of the project has the two bindings of the plan
// once each, with their condition, at version 3.
func checkProjectPolicy(t *testing.T, audit *gcptest.Audit) {
	t.Helper()
	if audit.Policy.Version != 3 || len(audit.Policy.Bindings) != 2 {
		t.Fatalf("policy: %+v", audit.Policy)
	}
	for _, binding := range audit.Policy.Bindings {
		if problem := bindingProblem(binding); problem != "" {
			t.Errorf("%s: %+v", problem, binding)
		}
	}
}

// bindingProblem says what is wrong with a binding of the project after the setup.
func bindingProblem(binding *crm.Binding) string {
	planner := "serviceAccount:clanker-planner@" + project + ".iam.gserviceaccount.com"
	switch {
	case binding.Role == "roles/container.admin" && (binding.Condition == nil ||
		binding.Condition.Expression != window):
		return "the condition is lost"
	case binding.Role == "roles/compute.viewer" && !slices.Equal(binding.Members,
		[]string{planner}):
		return "the members are wrong"
	}
	return ""
}

func TestSetupKeepsTheOtherBindingsOfTheProject(t *testing.T) {
	p := &gcptest.Project{Audit: &gcptest.Audit{}}
	s := services(t, p)
	other := "user:someone@example.test"
	if err := gcpaudit.Setup(t.Context(), s, plan(t), true); err != nil {
		t.Fatal(err)
	}
	p.Audit.Policy.Bindings[0].Members = append(p.Audit.Policy.Bindings[0].Members, other)
	if err := gcpaudit.Teardown(t.Context(), s, plan(t), true); err != nil {
		t.Fatal(err)
	}
	if len(p.Audit.Policy.Bindings) != 1 || !slices.Equal(p.Audit.Policy.Bindings[0].Members,
		[]string{other}) {
		t.Errorf("bindings: %+v", p.Audit.Policy.Bindings)
	}
}

func TestSetupRefusesAnAccountThatItDidNotMake(t *testing.T) {
	email := "clanker-planner@" + project + ".iam.gserviceaccount.com"
	p := &gcptest.Project{Audit: &gcptest.Audit{Accounts: map[string]*iam.ServiceAccount{
		email: {Email: email, Description: "Clanker planner"}}}}
	s := services(t, p)
	for name, run := range map[string]func() error{
		"setup":    func() error { return gcpaudit.Setup(t.Context(), s, plan(t), true) },
		"teardown": func() error { return gcpaudit.Teardown(t.Context(), s, plan(t), true) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "did not make it") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if n := changed(p); n != 0 {
		t.Errorf("%d calls changed the project", n)
	}
}

func TestPlanFromLeavesOutBucketsAndRefusesWhatItCannotMake(t *testing.T) {
	made := plan(t)
	if len(made.Skipped) != 1 || len(made.Bindings) != 3 {
		t.Errorf("plan: %+v", made)
	}
	var out bytes.Buffer
	gcpaudit.WritePlan(&out, made)
	if !strings.Contains(out.String(), "left out: roles/storage.objectViewer on the bucket") {
		t.Errorf("plan text:\n%s", out.String())
	}
	if _, err := gcpaudit.PlanFrom(rendered(), "other-project"); err == nil {
		t.Error("bindings planned for another project must fail")
	}
	custom := rendered()
	custom.CustomRoles = map[string][]string{"projects/other/roles/y": {"a.b.c"}}
	if _, err := gcpaudit.PlanFrom(custom, project); err == nil {
		t.Error("a custom role of another project must fail")
	}
}
