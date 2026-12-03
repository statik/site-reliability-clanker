package gcpaudit_test

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	iam "google.golang.org/api/iam/v1"
	troubleshooter "google.golang.org/api/policytroubleshooter/v3"

	"github.com/statik/site-reliability-clanker/internal/gcpaudit"
	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

type (
	tuple    = troubleshooter.GoogleCloudPolicytroubleshooterIamV3AccessTuple
	response = troubleshooter.GoogleCloudPolicytroubleshooterIamV3TroubleshootIamPolicyResponse
	allow    = troubleshooter.GoogleCloudPolicytroubleshooterIamV3AllowPolicyExplanation
	policy   = troubleshooter.GoogleCloudPolicytroubleshooterIamV3ExplainedAllowPolicy
	binding  = troubleshooter.GoogleCloudPolicytroubleshooterIamV3AllowBindingExplanation
	member   = troubleshooter.GoogleCloudPolicytroubleshooterIamV3AllowBindingExplanationAnnotatedAllowMembership
	deny     = troubleshooter.GoogleCloudPolicytroubleshooterIamV3DenyPolicyExplanation
)

const applier = "clanker-applier-30-data@" + project + ".iam.gserviceaccount.com"

// refusals answers Policy Troubleshooter as a project where the applier of 30-data has a role
// that lacks cloudsql.users.list, a role that holds cloudsql.instances.get behind a closed
// grant window, and a deny rule on secretmanager.secrets.get.
func refusals(asked *tuple) (*response, error) {
	matchedBinding := func(role, permission, state string) *binding {
		return &binding{Role: role, RolePermission: permission, AllowAccessState: state,
			CombinedMembership: &member{Membership: "MEMBERSHIP_MATCHED"},
			Condition: &troubleshooter.GoogleTypeExpr{Expression: `request.time < timestamp("1970-01-01T00:00:00Z")`}}
	}
	answer := &response{AccessTuple: asked, OverallAccessState: "CANNOT_ACCESS"}
	switch asked.Permission {
	case "cloudsql.users.list":
		answer.AllowPolicyExplanation = &allow{AllowAccessState: "ALLOW_ACCESS_STATE_NOT_GRANTED",
			ExplainedPolicies: []*policy{{FullResourceName: asked.FullResourceName,
				BindingExplanations: []*binding{matchedBinding("roles/cloudsql.viewer",
					"ROLE_PERMISSION_NOT_INCLUDED", "ALLOW_ACCESS_STATE_NOT_GRANTED")}}}}
	case "cloudsql.instances.get":
		answer.AllowPolicyExplanation = &allow{AllowAccessState: "ALLOW_ACCESS_STATE_NOT_GRANTED",
			ExplainedPolicies: []*policy{{FullResourceName: asked.FullResourceName,
				BindingExplanations: []*binding{matchedBinding("roles/cloudsql.admin",
					"ROLE_PERMISSION_INCLUDED", "ALLOW_ACCESS_STATE_NOT_GRANTED")}}}}
	case "secretmanager.secrets.get":
		answer.DenyPolicyExplanation = &deny{DenyAccessState: "DENY_ACCESS_STATE_DENIED"}
	default:
		answer.OverallAccessState = "CAN_ACCESS"
	}
	return answer, nil
}

func troubleshootProject() *gcptest.Project {
	return &gcptest.Project{Audit: &gcptest.Audit{Troubleshoot: refusals,
		Accounts: map[string]*iam.ServiceAccount{applier: {Email: applier}}}}
}

func TestTroubleshootExplainsEachRefusal(t *testing.T) {
	p := troubleshootProject()
	s := services(t, p)
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	vars := gcppermtable.Vars{Project: project, Env: "e"}
	outcomes, err := gcpaudit.Troubleshoot(t.Context(), s, gcpaudit.TroubleshootRequest{
		Project: project, Principal: applier, At: at,
		Accesses: gcpaudit.Accesses(loadTable(t), "applier-30-data", vars)})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"cloudsql.users.list":       "roles/cloudsql.viewer on //cloudresourcemanager.googleapis.com/projects/fixture-project lacks the permission",
		"cloudsql.instances.get":    "its condition is false",
		"secretmanager.secrets.get": "a deny policy denies it",
	}
	for _, outcome := range outcomes {
		reason := strings.Join(outcome.Reasons, "; ")
		if outcome.State != "CANNOT_ACCESS" || !strings.Contains(reason, want[outcome.Permission]) {
			t.Errorf("%s: %s %q", outcome.Permission, outcome.State, reason)
		}
	}
	calls := p.Calls("policytroubleshooter.iam.troubleshoot")
	if len(calls) != 3 || !strings.Contains(string(calls[0].Body), "2026-12-03T12:00:00Z") {
		t.Errorf("calls: %d, first %s", len(calls), calls[0].Body)
	}
	var out bytes.Buffer
	if refused := gcpaudit.WriteOutcomes(&out, loadTable(t), applier, outcomes); refused != 3 {
		t.Errorf("refused %d, want 3:\n%s", refused, out.String())
	}
}

func TestTroubleshootRefusesAnAccountThatDoesNotExist(t *testing.T) {
	p := troubleshootProject()
	s := services(t, p)
	_, err := gcpaudit.Troubleshoot(t.Context(), s, gcpaudit.TroubleshootRequest{
		Project: project, Principal: "clanker-planner@" + project + ".iam.gserviceaccount.com",
		Accesses: []gcpaudit.Access{{Permission: "compute.networks.get"}}})
	if !errors.Is(err, gcpaudit.ErrNoAccount) || !strings.Contains(err.Error(),
		"clanker gcp audit setup") {
		t.Fatalf("got %v", err)
	}
	if calls := p.Calls("policytroubleshooter.iam.troubleshoot"); len(calls) != 0 {
		t.Errorf("no troubleshoot call may happen for a missing account, got %d", len(calls))
	}
}

func TestTroubleshootSkipsAResourceThatGoogleCannotResolve(t *testing.T) {
	p := troubleshootProject()
	s := services(t, p)
	p.Fail("policytroubleshooter.iam.troubleshoot", gcptest.Error{Status: http.StatusBadRequest,
		Reason: "badRequest", Message: "INVALID_RESOURCE_NAME"})
	vars := gcppermtable.Vars{Project: project, Env: "e"}
	outcomes, err := gcpaudit.Troubleshoot(t.Context(), s, gcpaudit.TroubleshootRequest{
		Project: project, Principal: applier,
		Accesses: gcpaudit.Accesses(loadTable(t), "applier-30-data", vars)[2:]})
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || !strings.Contains(outcomes[0].Note, "cannot resolve") {
		t.Errorf("outcomes: %+v", outcomes)
	}
	_, err = gcpaudit.Troubleshoot(t.Context(), s, gcpaudit.TroubleshootRequest{
		Project: project, Principal: applier,
		Accesses: []gcpaudit.Access{{Permission: "compute.networks.get"}}})
	if err == nil {
		t.Error("a refused call on the project is an error, not a skipped access")
	}
}

func TestTroubleshootSaysWhatToDoWhenTheAPIIsDisabled(t *testing.T) {
	p := troubleshootProject()
	s := services(t, p)
	p.Fail("policytroubleshooter.iam.troubleshoot", gcptest.Error{Status: http.StatusForbidden,
		Reason: "SERVICE_DISABLED", Message: "Policy Troubleshooter API has not been used"})
	_, err := gcpaudit.Troubleshoot(t.Context(), s, gcpaudit.TroubleshootRequest{
		Project: project, Principal: applier,
		Accesses: []gcpaudit.Access{{Permission: "compute.networks.get"}}})
	if err == nil || !strings.Contains(err.Error(), "policytroubleshooter.googleapis.com is not "+
		"enabled") {
		t.Fatalf("got %v", err)
	}
}
