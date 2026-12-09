package gcpaudit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	crm "google.golang.org/api/cloudresourcemanager/v3"
	iam "google.golang.org/api/iam/v1"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

// Marker is the description of each service account that the setup makes. The teardown
// removes only accounts with it, and the setup refuses an account without it.
const Marker = "Made by clanker gcp audit setup for the permission audit; remove it with " +
	"clanker gcp audit teardown"

// Plan is what the setup makes in a project: the service accounts of the module
// agent-identities, its custom roles and their bindings on the project and on the service
// accounts. A binding
// on a bucket or a secret is left out: 00-bootstrap makes the state bucket and the secret of
// an environment, and the setup does not.
type Plan struct {
	Project  string
	Accounts []PlanAccount
	Roles    []PlanRole
	Bindings []gcppermtable.Binding
	// Skipped says what the setup leaves out.
	Skipped []string
}

// PlanAccount is one service account of the plan.
type PlanAccount struct {
	Identity string
	Email    string
}

// PlanFrom makes the plan of the setup from the bindings that the module plans for the
// project. It refuses a plan for another project.
func PlanFrom(rendered gcppermtable.Rendered, project string) (Plan, error) {
	roles, err := planRoles(rendered.CustomRoles, project)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Project: project, Roles: roles}
	for _, identity := range sortedKeys(rendered.Accounts) {
		plan.Accounts = append(plan.Accounts, PlanAccount{Identity: identity,
			Email: gcppermtable.AccountEmail(rendered.Accounts[identity], project)})
	}
	for _, binding := range rendered.Bindings {
		switch binding.Level {
		case gcppermtable.LevelBucket, gcppermtable.LevelSecret:
			plan.Skipped = append(plan.Skipped, fmt.Sprintf("%s on the %s %s for %s",
				binding.Role, binding.Level, binding.Target, binding.Identity))
			continue
		case gcppermtable.LevelProject:
			if binding.Target != project {
				return Plan{}, fmt.Errorf("the bindings were planned for the project %s, not "+
					"%s: render them with --project %s", binding.Target, project, project)
			}
		}
		plan.Bindings = append(plan.Bindings, binding)
	}
	return plan, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (p Plan) email(identity string) string {
	for _, account := range p.Accounts {
		if account.Identity == identity {
			return account.Email
		}
	}
	return ""
}

// WritePlan writes what the setup makes.
func WritePlan(w io.Writer, plan Plan) {
	fmt.Fprintf(w, "The setup makes %d service accounts, %d custom roles and %d bindings in "+
		"the project %s:\n", len(plan.Accounts), len(plan.Roles), len(plan.Bindings),
		plan.Project)
	for _, role := range plan.Roles {
		fmt.Fprintf(w, "  custom role %s: %s\n", role.Name, strings.Join(role.Permissions, ", "))
	}
	for _, account := range plan.Accounts {
		fmt.Fprintf(w, "  %s\n", account.Email)
		for _, binding := range plan.Bindings {
			if binding.Identity != account.Identity {
				continue
			}
			where := "on the project"
			if binding.Level == gcppermtable.LevelServiceAccount {
				where = "on " + plan.email(binding.Target)
			}
			fmt.Fprintf(w, "    %s %s", binding.Role, where)
			if binding.Condition != "" {
				fmt.Fprintf(w, " if %s", binding.Condition)
			}
			fmt.Fprintln(w)
		}
	}
	for _, skipped := range plan.Skipped {
		fmt.Fprintf(w, "  left out: %s\n", skipped)
	}
}

// ErrNotConfirmed means that the setup or the teardown was not confirmed, so it changed
// nothing.
var ErrNotConfirmed = errors.New("not confirmed")

// Setup makes the service accounts and the bindings of the plan. Without yes it changes
// nothing and returns ErrNotConfirmed. It refuses an account or a custom role of the plan
// that exists without the Marker, before any change: such an account may be a real agent
// identity. The custom roles come before the bindings that name them.
func Setup(ctx context.Context, s Services, plan Plan, yes bool) error {
	existing, err := s.ownAccounts(ctx, plan)
	if err != nil {
		return err
	}
	existingRoles, err := s.ownRoles(ctx, plan)
	if err != nil {
		return err
	}
	if !yes {
		return ErrNotConfirmed
	}
	if err := s.createMissing(ctx, plan, existing); err != nil {
		return err
	}
	if err := s.ensureRoles(ctx, plan, existingRoles); err != nil {
		return err
	}
	if err := s.changeProjectPolicy(ctx, plan.Project, func(policy *crm.Policy) {
		for _, binding := range plan.Bindings {
			if binding.Level == gcppermtable.LevelProject {
				addMember(policy, binding, "serviceAccount:"+plan.email(binding.Identity))
			}
		}
	}); err != nil {
		return err
	}
	return s.grantOnAccounts(ctx, plan)
}

// createMissing makes each account of the plan that does not exist yet.
func (s Services) createMissing(ctx context.Context, plan Plan, existing map[string]bool) error {
	for _, account := range plan.Accounts {
		if existing[account.Email] {
			continue
		}
		if err := s.createAccount(ctx, plan.Project, account); err != nil {
			return err
		}
	}
	return nil
}

// ownAccounts reads each account of the plan and returns the ones that exist with the
// Marker. An account that exists without it is an error.
func (s Services) ownAccounts(ctx context.Context, plan Plan) (map[string]bool, error) {
	own := map[string]bool{}
	for _, account := range plan.Accounts {
		name := "projects/" + plan.Project + "/serviceAccounts/" + account.Email
		found, err := s.IAM.Projects.ServiceAccounts.Get(name).Context(ctx).Do()
		switch {
		case statusOf(err) == http.StatusNotFound:
			continue
		case err != nil:
			return nil, explainAPI(fmt.Errorf("read the service account %s: %w",
				account.Email, err), "iam.googleapis.com", plan.Project)
		case found.Description != Marker:
			return nil, fmt.Errorf("the service account %s exists and the audit setup did "+
				"not make it; it may be a real agent identity, so the setup and the "+
				"teardown leave the project as it is", account.Email)
		}
		own[account.Email] = true
	}
	return own, nil
}

func (s Services) createAccount(ctx context.Context, project string, account PlanAccount) error {
	id, _, _ := strings.Cut(account.Email, "@")
	request := &iam.CreateServiceAccountRequest{AccountId: id,
		ServiceAccount: &iam.ServiceAccount{DisplayName: "Audit " + account.Identity,
			Description: Marker}}
	if _, err := s.IAM.Projects.ServiceAccounts.Create("projects/"+project,
		request).Context(ctx).Do(); err != nil {
		return fmt.Errorf("make the service account %s: %w", account.Email, err)
	}
	return nil
}

// policyVersion 3 keeps the conditions of the bindings. A policy read at a lower version
// hides them, and writing it back would break them.
const policyVersion = 3

// changeProjectPolicy reads the IAM policy of the project, changes it and writes it back
// with its etag, so that a change made in between fails the write instead of being lost.
func (s Services) changeProjectPolicy(ctx context.Context, project string,
	change func(*crm.Policy)) error {
	resource := "projects/" + project
	policy, err := s.ResourceManager.Projects.GetIamPolicy(resource, &crm.GetIamPolicyRequest{
		Options: &crm.GetPolicyOptions{RequestedPolicyVersion: policyVersion}}).Context(ctx).Do()
	if err != nil {
		return explainAPI(fmt.Errorf("read the IAM policy of %s: %w", resource, err),
			"cloudresourcemanager.googleapis.com", project)
	}
	change(policy)
	policy.Version = policyVersion
	if _, err := s.ResourceManager.Projects.SetIamPolicy(resource, &crm.SetIamPolicyRequest{
		Policy: policy}).Context(ctx).Do(); err != nil {
		return fmt.Errorf("write the IAM policy of %s: %w", resource, err)
	}
	return nil
}

// addMember adds a member to the binding of a policy with the role and the condition of
// binding, or a new binding.
func addMember(policy *crm.Policy, binding gcppermtable.Binding, member string) {
	for _, existing := range policy.Bindings {
		if existing.Role == binding.Role && conditionText(existing.Condition) ==
			binding.Condition {
			if !slices.Contains(existing.Members, member) {
				existing.Members = append(existing.Members, member)
			}
			return
		}
	}
	added := &crm.Binding{Role: binding.Role, Members: []string{member}}
	if binding.Condition != "" {
		added.Condition = &crm.Expr{Title: "clanker-audit", Expression: binding.Condition}
	}
	policy.Bindings = append(policy.Bindings, added)
}

func conditionText(condition *crm.Expr) string {
	if condition == nil {
		return ""
	}
	return condition.Expression
}

// grantOnAccounts adds the bindings of the plan on service accounts, such as the right of an
// applier to act as the node account.
func (s Services) grantOnAccounts(ctx context.Context, plan Plan) error {
	for _, binding := range plan.Bindings {
		if binding.Level != gcppermtable.LevelServiceAccount {
			continue
		}
		target := "projects/" + plan.Project + "/serviceAccounts/" + plan.email(binding.Target)
		policy, err := s.IAM.Projects.ServiceAccounts.GetIamPolicy(target).
			OptionsRequestedPolicyVersion(policyVersion).Context(ctx).Do()
		if err != nil {
			return fmt.Errorf("read the IAM policy of %s: %w", target, err)
		}
		member := "serviceAccount:" + plan.email(binding.Identity)
		policy.Bindings = append(policy.Bindings, &iam.Binding{Role: binding.Role,
			Members: []string{member}, Condition: iamCondition(binding.Condition)})
		policy.Version = policyVersion
		if _, err := s.IAM.Projects.ServiceAccounts.SetIamPolicy(target,
			&iam.SetIamPolicyRequest{Policy: policy}).Context(ctx).Do(); err != nil {
			return fmt.Errorf("write the IAM policy of %s: %w", target, err)
		}
	}
	return nil
}

func iamCondition(expression string) *iam.Expr {
	if expression == "" {
		return nil
	}
	return &iam.Expr{Title: "clanker-audit", Expression: expression}
}

// Teardown removes what the setup made: the members of the accounts of the plan from the
// IAM policy of the project, the accounts, with their own policies, and the custom roles.
// Without yes it changes nothing and returns ErrNotConfirmed. It refuses, before any change,
// an account or a custom role of the plan that exists without the Marker.
func Teardown(ctx context.Context, s Services, plan Plan, yes bool) error {
	own, err := s.ownAccounts(ctx, plan)
	if err != nil {
		return err
	}
	ownRoles, err := s.ownRoles(ctx, plan)
	if err != nil {
		return err
	}
	if !yes {
		return ErrNotConfirmed
	}
	if len(own) == 0 && len(ownRoles) == 0 {
		return nil
	}
	if err := s.changeProjectPolicy(ctx, plan.Project, func(policy *crm.Policy) {
		removeMembers(policy, own)
	}); err != nil {
		return err
	}
	for _, account := range plan.Accounts {
		if !own[account.Email] {
			continue
		}
		name := "projects/" + plan.Project + "/serviceAccounts/" + account.Email
		if _, err := s.IAM.Projects.ServiceAccounts.Delete(name).Context(ctx).Do(); err != nil {
			return fmt.Errorf("delete the service account %s: %w", account.Email, err)
		}
	}
	return s.deleteRoles(ctx, ownRoles)
}

// removeMembers takes the accounts out of each binding of a policy, and drops a binding that
// is left with no member.
func removeMembers(policy *crm.Policy, accounts map[string]bool) {
	kept := policy.Bindings[:0]
	for _, binding := range policy.Bindings {
		binding.Members = slices.DeleteFunc(binding.Members, func(member string) bool {
			return accounts[strings.TrimPrefix(member, "serviceAccount:")]
		})
		if len(binding.Members) > 0 {
			kept = append(kept, binding)
		}
	}
	policy.Bindings = kept
}
