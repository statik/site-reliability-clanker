package gcpaudit_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	iam "google.golang.org/api/iam/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpaudit"
	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

const (
	roleID   = "clanker_env_address_labels"
	roleName = "projects/" + project + "/roles/" + roleID
	setLabel = "compute.addresses.setLabels"
)

// planWithRole is the plan of an applier that holds a custom role of one permission.
func planWithRole(t *testing.T) gcpaudit.Plan {
	t.Helper()
	r := gcppermtable.Rendered{
		Accounts: map[string]string{"applier-10-network": "clanker-env-apply-10"},
		Bindings: []gcppermtable.Binding{{Identity: "applier-10-network", Role: roleName,
			Level: gcppermtable.LevelProject, Target: project}},
		CustomRoles: map[string][]string{roleName: {setLabel}},
	}
	made, err := gcpaudit.PlanFrom(r, project)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func TestSetupMakesTheCustomRoleWithTheMarkerBeforeItsBinding(t *testing.T) {
	p := &gcptest.Project{}
	s := services(t, p)
	made := planWithRole(t)
	var out bytes.Buffer
	gcpaudit.WritePlan(&out, made)
	if !strings.Contains(out.String(), "custom role "+roleName+": "+setLabel) {
		t.Errorf("plan text:\n%s", out.String())
	}
	for range 2 {
		if err := gcpaudit.Setup(t.Context(), s, made, true); err != nil {
			t.Fatal(err)
		}
	}
	role := p.Audit.CustomRoles[roleName]
	if role == nil || role.Description != gcpaudit.Marker || role.Stage != "GA" ||
		!slices.Equal(role.IncludedPermissions, []string{setLabel}) {
		t.Fatalf("role: %+v", role)
	}
	if n := len(p.Calls("iam.projects.roles.create")); n != 1 {
		t.Errorf("%d creates, want 1: a second setup reuses the role", n)
	}
	binding := p.Audit.Policy.Bindings[0]
	if binding.Role != roleName || len(binding.Members) != 1 {
		t.Errorf("binding: %+v", binding)
	}
}

func TestSetupRefusesACustomRoleWithoutTheMarkerBeforeAnyChange(t *testing.T) {
	p := &gcptest.Project{Audit: &gcptest.Audit{CustomRoles: map[string]*iam.Role{
		roleName: {Name: roleName, Description: "Made by a person",
			IncludedPermissions: []string{setLabel}}}}}
	s := services(t, p)
	for name, run := range map[string]func() error{
		"setup":    func() error { return gcpaudit.Setup(t.Context(), s, planWithRole(t), true) },
		"teardown": func() error { return gcpaudit.Teardown(t.Context(), s, planWithRole(t), true) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "did not make") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if n := changed(p) + len(p.Calls("iam.projects.roles.create")) +
		len(p.Calls("iam.projects.roles.patch")) + len(p.Calls("iam.projects.roles.delete")); n != 0 {
		t.Errorf("%d calls changed the project", n)
	}
}

func TestSetupWithoutConfirmationMakesNoCustomRole(t *testing.T) {
	p := &gcptest.Project{}
	s := services(t, p)
	if err := gcpaudit.Setup(t.Context(), s, planWithRole(t), false); !errors.Is(err,
		gcpaudit.ErrNotConfirmed) {
		t.Fatalf("got %v", err)
	}
	if len(p.Calls("iam.projects.roles.create")) != 0 {
		t.Error("a role was made without confirmation")
	}
}

func TestSetupSetsThePermissionsOfItsRoleAndUndeletesIt(t *testing.T) {
	p := &gcptest.Project{Audit: &gcptest.Audit{CustomRoles: map[string]*iam.Role{
		roleName: {Name: roleName, Description: gcpaudit.Marker, Deleted: true,
			IncludedPermissions: []string{setLabel, "compute.addresses.delete"}}}}}
	s := services(t, p)
	if err := gcpaudit.Setup(t.Context(), s, planWithRole(t), true); err != nil {
		t.Fatal(err)
	}
	role := p.Audit.CustomRoles[roleName]
	if role.Deleted || !slices.Equal(role.IncludedPermissions, []string{setLabel}) {
		t.Errorf("role: %+v", role)
	}
}

func TestTeardownDeletesTheCustomRoleAndItsBinding(t *testing.T) {
	p := &gcptest.Project{}
	s := services(t, p)
	made := planWithRole(t)
	if err := gcpaudit.Setup(t.Context(), s, made, true); err != nil {
		t.Fatal(err)
	}
	if err := gcpaudit.Teardown(t.Context(), s, made, true); err != nil {
		t.Fatal(err)
	}
	if !p.Audit.CustomRoles[roleName].Deleted || len(p.Audit.Policy.Bindings) != 0 ||
		len(p.Audit.Accounts) != 0 {
		t.Errorf("left: %+v %+v", p.Audit.CustomRoles[roleName], p.Audit.Policy.Bindings)
	}
	if err := gcpaudit.Teardown(t.Context(), s, made, true); err != nil {
		t.Fatalf("a second teardown: %v", err)
	}
}
