package gcpaudit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	pt "google.golang.org/api/policytroubleshooter/v3"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

// Access is one permission on one resource that a principal needs, with the entries of the
// table that need it.
type Access struct {
	Permission string
	// Resource is the full resource name, or "" for the project.
	Resource string
	Entries  []int
	// Skip says why the access is not checked, such as a placeholder without a value.
	Skip string
}

// Accesses returns each distinct permission and resource that an identity needs in the
// table: planner, applier-<layer> or person. An entry whose resource names a placeholder
// without a value is not checked; it says which value to give.
func Accesses(table gcppermtable.Table, identity string, vars gcppermtable.Vars) []Access {
	var accesses []Access
	index := map[string]int{}
	for i, entry := range table.Entries {
		if !slices.Contains(entry.Identities(), identity) {
			continue
		}
		resource, skip := "", ""
		if entry.On != "" {
			expanded, err := vars.Expand(entry.On)
			resource, skip = expanded, ""
			if err != nil {
				resource, skip = entry.On, err.Error()
			}
		}
		for _, permission := range entry.Permissions {
			key := permission + " " + resource
			if at, found := index[key]; found {
				accesses[at].Entries = append(accesses[at].Entries, i+1)
				continue
			}
			index[key] = len(accesses)
			accesses = append(accesses, Access{Permission: permission, Resource: resource,
				Entries: []int{i + 1}, Skip: skip})
		}
	}
	return accesses
}

// Outcome is the answer of Policy Troubleshooter for one access.
type Outcome struct {
	Access
	// State is CAN_ACCESS, CANNOT_ACCESS, UNKNOWN_INFO or UNKNOWN_CONDITIONAL, or "" when
	// the access was not checked.
	State   string
	Reasons []string
	// Note says why the access was not checked.
	Note string
}

// TroubleshootRequest is what to troubleshoot.
type TroubleshootRequest struct {
	Project string
	// Principal is the email of a service account or of a Google account.
	Principal string
	Accesses  []Access
	// At is the time of the request that the conditions of the bindings see.
	At time.Time
}

// ErrNoAccount means that the service account to troubleshoot does not exist.
var ErrNoAccount = errors.New("the service account does not exist")

// Troubleshoot asks Policy Troubleshooter, with the allow and the deny policies, whether the
// principal has each access, and explains each refusal. It changes nothing.
func Troubleshoot(ctx context.Context, s Services, request TroubleshootRequest) ([]Outcome,
	error) {
	if err := s.checkAccount(ctx, request.Principal); err != nil {
		return nil, err
	}
	outcomes := make([]Outcome, 0, len(request.Accesses))
	for _, access := range request.Accesses {
		outcome, err := s.troubleshootOne(ctx, request, access)
		if err != nil {
			return nil, err
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

// checkAccount makes sure that a service account to troubleshoot exists: Policy
// Troubleshooter would answer for an account that does not exist as if it had no role.
func (s Services) checkAccount(ctx context.Context, principal string) error {
	local, domain, found := strings.Cut(principal, "@")
	if !found || local == "" || !strings.HasSuffix(domain, ".gserviceaccount.com") {
		return nil
	}
	project := strings.TrimSuffix(domain, ".iam.gserviceaccount.com")
	if project == domain {
		project = "-"
	}
	name := "projects/" + project + "/serviceAccounts/" + principal
	_, err := s.IAM.Projects.ServiceAccounts.Get(name).Context(ctx).Do()
	switch statusOf(err) {
	case 0:
		return nil
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s. Make the agent identities in the project first, with "+
			"`clanker gcp audit setup` (docs/HANDOFF.md, \"The Google Cloud permission "+
			"audit\"), or give the email of an account that exists", ErrNoAccount, principal)
	case http.StatusForbidden:
		return fmt.Errorf("the caller may not read the service account %s, so the audit "+
			"cannot tell that it exists; it needs iam.serviceAccounts.get: %w", principal, err)
	}
	return fmt.Errorf("read the service account %s: %w", principal, err)
}

func (s Services) troubleshootOne(ctx context.Context, request TroubleshootRequest,
	access Access) (Outcome, error) {
	outcome := Outcome{Access: access}
	if access.Skip != "" {
		outcome.Note = "not checked: " + access.Skip
		return outcome, nil
	}
	resource := access.Resource
	if resource == "" {
		resource = ProjectName(request.Project)
	}
	tuple := &pt.GoogleCloudPolicytroubleshooterIamV3AccessTuple{
		Principal: request.Principal, Permission: access.Permission, FullResourceName: resource,
		ConditionContext: &pt.GoogleCloudPolicytroubleshooterIamV3ConditionContext{
			Request: &pt.GoogleCloudPolicytroubleshooterIamV3ConditionContextRequest{
				ReceiveTime: request.At.UTC().Format(time.RFC3339)}}}
	call := &pt.GoogleCloudPolicytroubleshooterIamV3TroubleshootIamPolicyRequest{
		AccessTuple: tuple}
	answer, err := retry(ctx, s.Pause, func() (*ptResponse, error) {
		return s.Troubleshooter.Iam.Troubleshoot(call).Context(ctx).Do()
	})
	if err != nil {
		return troubleshootFailure(outcome, request.Project, resource, err)
	}
	outcome.State = answer.OverallAccessState
	outcome.Reasons = explain(answer)
	return outcome, nil
}

// troubleshootFailure turns a refused call into an access that was not checked, when Google
// cannot resolve a resource that is not the project, or into an error that says what to do.
func troubleshootFailure(outcome Outcome, project, resource string, err error) (Outcome,
	error) {
	status := statusOf(err)
	switch {
	case outcome.Resource != "" && (status == http.StatusBadRequest ||
		status == http.StatusNotFound):
		outcome.Note = "not checked: Google cannot resolve " + outcome.Resource +
			", which may not exist yet: " + err.Error()
		return outcome, nil
	case apiDisabled(err):
		return Outcome{}, explainAPI(err, "policytroubleshooter.googleapis.com", project)
	case status == http.StatusForbidden:
		return Outcome{}, fmt.Errorf("the caller may not troubleshoot %s: it needs to read "+
			"the allow and deny policies, for example with roles/iam.securityReviewer and "+
			"roles/iam.denyReviewer: %w", resource, err)
	}
	return Outcome{}, fmt.Errorf("troubleshoot %s on %s: %w", outcome.Permission, resource,
		err)
}

// The messages of Policy Troubleshooter that the audit reads.
type (
	ptResponse = pt.GoogleCloudPolicytroubleshooterIamV3TroubleshootIamPolicyResponse
	ptDeny     = pt.GoogleCloudPolicytroubleshooterIamV3DenyPolicyExplanation
	ptAllow    = pt.GoogleCloudPolicytroubleshooterIamV3AllowPolicyExplanation
	ptBinding  = pt.GoogleCloudPolicytroubleshooterIamV3AllowBindingExplanation
)

// Answers of Policy Troubleshooter.
const (
	canAccess      = "CAN_ACCESS"
	denied         = "DENY_ACCESS_STATE_DENIED"
	allowGranted   = "ALLOW_ACCESS_STATE_GRANTED"
	allowUnknown   = "ALLOW_ACCESS_STATE_UNKNOWN_INFO"
	matched        = "MEMBERSHIP_MATCHED"
	notIncluded    = "ROLE_PERMISSION_NOT_INCLUDED"
	included       = "ROLE_PERMISSION_INCLUDED"
	roleUnknown    = "ROLE_PERMISSION_UNKNOWN_INFO"
	allowCondition = "ALLOW_ACCESS_STATE_UNKNOWN_CONDITIONAL"
)

// explain turns an answer that refuses or cannot decide into reasons.
func explain(answer *ptResponse) []string {
	if answer.OverallAccessState == canAccess {
		return nil
	}
	var reasons []string
	if deny := answer.DenyPolicyExplanation; deny != nil && deny.DenyAccessState == denied {
		reasons = append(reasons, denyReasons(deny)...)
	}
	if allow := answer.AllowPolicyExplanation; allow != nil {
		switch allow.AllowAccessState {
		case allowGranted:
		case allowUnknown:
			reasons = append(reasons, "the caller cannot read every allow policy that "+
				"applies, so Policy Troubleshooter cannot decide")
		default:
			reasons = append(reasons, allowReasons(allow)...)
		}
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "Policy Troubleshooter answers "+answer.OverallAccessState+
			" with no binding or rule that explains it")
	}
	return reasons
}

func denyReasons(deny *ptDeny) []string {
	var reasons []string
	for _, resource := range deny.ExplainedResources {
		for _, policy := range resource.ExplainedPolicies {
			if policy.DenyAccessState != denied {
				continue
			}
			name := "a deny policy"
			if policy.Policy != nil {
				name = "the deny policy " + policy.Policy.Name
			}
			reasons = append(reasons, name+" on "+resource.FullResourceName+" denies it")
		}
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "a deny policy denies it")
	}
	return reasons
}

func allowReasons(allow *ptAllow) []string {
	var reasons []string
	for _, policy := range allow.ExplainedPolicies {
		for _, binding := range policy.BindingExplanations {
			membership := binding.CombinedMembership
			if membership == nil || membership.Membership != matched {
				continue
			}
			if reason := bindingReason(policy.FullResourceName, binding); reason != "" {
				reasons = append(reasons, reason)
			}
		}
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "no role binding on the resource or its ancestors names "+
			"the principal")
	}
	return reasons
}

// bindingReason says why a binding of the principal does not grant the permission.
func bindingReason(resource string, binding *ptBinding) string {
	where := binding.Role + " on " + resource
	switch {
	case binding.RolePermission == notIncluded:
		return where + " lacks the permission"
	case binding.RolePermission == roleUnknown:
		return "the caller cannot read the role " + binding.Role
	case binding.RolePermission != included:
		return ""
	case binding.AllowAccessState == allowCondition:
		return where + " holds it if its condition holds, which the request context cannot " +
			"decide: " + expression(binding)
	case binding.AllowAccessState != allowGranted:
		return where + " holds it, but its condition is false at the time of the request: " +
			expression(binding)
	}
	return ""
}

func expression(binding *ptBinding) string {
	if binding.Condition == nil {
		return "(no condition)"
	}
	return binding.Condition.Expression
}

// WriteOutcomes writes the answers for a principal and returns the number of accesses that
// Policy Troubleshooter refused or could not decide.
func WriteOutcomes(w io.Writer, table gcppermtable.Table, principal string,
	outcomes []Outcome) int {
	failures, granted, unchecked := 0, 0, 0
	for _, outcome := range outcomes {
		switch {
		case outcome.Note != "":
			unchecked++
		case outcome.State == canAccess:
			granted++
		default:
			failures++
		}
	}
	fmt.Fprintf(w, "Policy Troubleshooter for %s: %d accesses, %d granted, %d refused or "+
		"undecided, %d not checked.\n", principal, len(outcomes), granted, failures, unchecked)
	for _, outcome := range outcomes {
		if outcome.State == canAccess {
			continue
		}
		fmt.Fprintf(w, "\n%s on %s (entries %s)\n", outcome.Permission,
			resourceOrProject(outcome.Resource), entryTitles(table, outcome.Entries))
		if outcome.Note != "" {
			fmt.Fprintln(w, "  "+outcome.Note)
			continue
		}
		fmt.Fprintf(w, "  %s\n", outcome.State)
		for _, reason := range outcome.Reasons {
			fmt.Fprintln(w, "  - "+reason)
		}
	}
	return failures
}

func resourceOrProject(resource string) string {
	if resource == "" {
		return "the project"
	}
	return resource
}

func entryTitles(table gcppermtable.Table, entries []int) string {
	titles := make([]string, 0, len(entries))
	for _, entry := range entries {
		title := fmt.Sprintf("%d", entry)
		if entry-1 < len(table.Entries) {
			title += " " + table.Entries[entry-1].Title()
			if gap := table.Entries[entry-1].Gap; gap != "" {
				title += ", known gap " + gap
			}
		}
		titles = append(titles, title)
	}
	return strings.Join(titles, "; ")
}
