package gcppermtable

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// sensitiveResources are the resources whose changes are sensitive: secrets, the objects and
// buckets of Cloud Storage, keys, service accounts and their keys, and Kubernetes secrets.
// Secret Manager and Cloud KMS are sensitive as a whole.
var sensitiveResources = []string{"storage.objects", "storage.buckets", "storage.managedFolders",
	"iam.serviceAccounts", "iam.serviceAccountKeys", "container.secrets"}

// contentResources are the sensitive resources whose reads show their content: the state is
// in objects, and a Kubernetes list returns the data of each Secret.
var contentResources = []string{"storage.objects", "container.secrets"}

// Sensitive tells whether a permission reads or changes a secret, the state, a key or a
// credential, or changes an IAM policy. Reading the metadata of such a resource (get, list...,
// show..., getIamPolicy) is not sensitive, except a get or a list of a resource whose reads
// show its content. Accessing a secret version and minting a token are sensitive.
func Sensitive(permission string) bool {
	dot := strings.LastIndex(permission, ".")
	resource, verb := permission[:dot], permission[dot+1:]
	switch {
	case verb == "setIamPolicy":
		return true
	case verb == "getIamPolicy" || !sensitiveResource(resource):
		return false
	case verb == "get" || verb == "list":
		return slices.Contains(contentResources, resource)
	}
	return !strings.HasPrefix(verb, "list") && !strings.HasPrefix(verb, "show")
}

// sensitiveResource tells whether a resource, such as storage.objects, is sensitive.
func sensitiveResource(resource string) bool {
	service, _, _ := strings.Cut(resource, ".")
	return service == "secretmanager" || service == "cloudkms" ||
		slices.Contains(sensitiveResources, resource)
}

// Verdict is the answer of the check for one need: whether a binding of the identity grants
// the permission on the resource.
type Verdict struct {
	Need
	Granted bool
	// Reason says why the permission is refused.
	Reason string
	// By names the roles that grant it.
	By []string
	// Unverified means that only bindings whose condition the check cannot evaluate grant
	// it: a live check must tell.
	Unverified bool
}

// EntryResult is the verdict of an entry: Refused holds the needs that no binding grants,
// and Unverified the needs that only a condition that the check cannot evaluate grants.
type EntryResult struct {
	Entry      int
	Refused    []Verdict
	Unverified []Verdict
}

// RoleFinding is what one role of an agent identity grants beyond its entries.
type RoleFinding struct {
	Identity string
	Role     string
	Levels   []string
	// Needed counts the permissions of the role that the entries of the identity need.
	Needed int
	// Surplus are the permissions of the role that no entry of the identity needs.
	Surplus []string
	// Gated are the surplus that fails the check unless the binding is listed: each
	// sensitive surplus (any surplus for a custom role), and each sensitive permission that
	// the binding grants on more resources than the entries name, with the reason.
	Gated []string
	// Listed is the overgrant of the table for the binding, or nil.
	Listed *Overgrant
}

// Report is the result of the offline check.
type Report struct {
	Entries  []EntryResult
	Findings []RoleFinding
	// Unjudged are the roles of the accounts that the table does not name, by identity.
	Unjudged map[string][]string
	// Problems are the reasons for which the check fails.
	Problems []string
}

// checker holds what the check needs to answer.
type checker struct {
	table    Table
	rendered Rendered
	roles    RoleSnapshot
	vars     Vars
}

// Check evaluates the entries of the agent identities against the bindings of the module.
// vars are the values of the tofu test that rendered the bindings.
func Check(table Table, rendered Rendered, roles RoleSnapshot, vars Vars) (Report, error) {
	c := checker{table: table, rendered: rendered, roles: roles, vars: vars}
	if err := c.knownRoles(); err != nil {
		return Report{}, err
	}
	needs, err := table.Needs(vars, AgentIdentities()...)
	if err != nil {
		return Report{}, err
	}
	report := Report{Unjudged: c.unjudged()}
	for _, identity := range AgentIdentities() {
		if _, found := rendered.Accounts[identity]; !found {
			report.Problems = append(report.Problems, fmt.Sprintf("the module makes no "+
				"service account for %s, which the table names", identity))
		}
	}
	report.Entries, report.Problems = c.entryResults(needs, report.Problems)
	report.Findings = c.findings(needs)
	report.Problems = append(report.Problems, c.overgrantProblems(report.Findings)...)
	return report, nil
}

// knownRoles fails when a binding names a role whose permissions the check does not know.
func (c checker) knownRoles() error {
	var missing []string
	for _, binding := range c.rendered.Bindings {
		if _, err := c.permissionsOf(binding.Role); err != nil {
			missing = append(missing, binding.Role)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return fmt.Errorf("the check does not know the permissions of %s: add each predefined "+
		"role to %s with `clanker gcp audit roles`", strings.Join(slices.Compact(missing),
		", "), RolesPath)
}

func (c checker) permissionsOf(role string) ([]string, error) {
	if strings.HasPrefix(role, "roles/") {
		permissions, found := c.roles.Roles[role]
		if !found {
			return nil, fmt.Errorf("no predefined role %s", role)
		}
		return permissions, nil
	}
	permissions, found := c.rendered.CustomRoles[role]
	if !found {
		return nil, fmt.Errorf("no custom role %s", role)
	}
	return permissions, nil
}

// unjudged lists the roles of each account that the table does not name.
func (c checker) unjudged() map[string][]string {
	unjudged := map[string][]string{}
	for _, binding := range c.rendered.Bindings {
		if !isAgentIdentity(binding.Identity) {
			unjudged[binding.Identity] = append(unjudged[binding.Identity], binding.Role)
		}
	}
	for identity, roles := range unjudged {
		slices.Sort(roles)
		unjudged[identity] = slices.Compact(roles)
	}
	return unjudged
}

// verdict answers one need.
func (c checker) verdict(need Need) Verdict {
	verdict := Verdict{Need: need}
	if slices.Contains(c.rendered.Denied[need.Identity], need.Permission) {
		verdict.Reason = "the deny policy of the module refuses it"
		return verdict
	}
	best := no
	for _, binding := range c.rendered.Bindings {
		holds := c.grants(binding, need)
		if holds != no {
			verdict.By = append(verdict.By, binding.Role)
		}
		best = max(best, holds)
	}
	verdict.Granted, verdict.Unverified = best != no, best == maybe
	if !verdict.Granted {
		verdict.Reason = "no role of " + need.Identity + " that applies to the resource holds it"
	}
	return verdict
}

// grants tells whether a binding grants a need: yes, no, or maybe when its condition is one
// that the check cannot evaluate.
func (c checker) grants(binding Binding, need Need) truth {
	if binding.Identity != need.Identity || !c.covers(binding, need.Resource) {
		return no
	}
	permissions, _ := c.permissionsOf(binding.Role)
	if !slices.Contains(permissions, need.Permission) {
		return no
	}
	if binding.Condition == "" {
		return yes
	}
	return evaluate(binding.Condition, resourceName(need.Resource, c.vars.Project))
}

// covers tells whether a binding applies to a resource: a binding on the project applies to
// each resource of the project, one on a bucket to the bucket and its objects, and one on a
// service account to that account. "" is the project.
func (c checker) covers(binding Binding, resource string) bool {
	switch binding.Level {
	case LevelProject:
		return binding.Target == c.vars.Project
	case LevelBucket:
		bucket := "//storage.googleapis.com/projects/_/buckets/" + binding.Target
		return resource == bucket || strings.HasPrefix(resource, bucket+"/")
	case LevelServiceAccount:
		return resource == c.accountName(binding.Target)
	case LevelSecret:
		return resource == c.secretName(binding.Target)
	}
	return false
}

// secretName is the full resource name of a secret, given by its ID or by its name.
func (c checker) secretName(secret string) string {
	if !strings.HasPrefix(secret, "projects/") {
		secret = "projects/" + c.vars.Project + "/secrets/" + secret
	}
	return "//secretmanager.googleapis.com/" + secret
}

// accountName is the full resource name of the service account of an identity.
func (c checker) accountName(identity string) string {
	email := AccountEmail(c.rendered.Accounts[identity], c.vars.Project)
	return "//iam.googleapis.com/projects/" + c.vars.Project + "/serviceAccounts/" + email
}

// AccountEmail is the email of a service account of a project.
func AccountEmail(accountID, project string) string {
	return accountID + "@" + project + ".iam.gserviceaccount.com"
}

// entryResults answers each need and judges each entry with its gap.
func (c checker) entryResults(needs []Need, problems []string) ([]EntryResult, []string) {
	byEntry := map[int]*EntryResult{}
	for _, need := range needs {
		result, found := byEntry[need.Entry]
		if !found {
			result = &EntryResult{Entry: need.Entry}
			byEntry[need.Entry] = result
		}
		switch verdict := c.verdict(need); {
		case !verdict.Granted:
			result.Refused = append(result.Refused, verdict)
		case verdict.Unverified:
			result.Unverified = append(result.Unverified, verdict)
		}
	}
	results := make([]EntryResult, 0, len(byEntry))
	for _, index := range slices.Sorted(maps.Keys(byEntry)) {
		results = append(results, *byEntry[index])
		if problem := c.judge(*byEntry[index]); problem != "" {
			problems = append(problems, problem)
		}
	}
	return results, problems
}

// judge returns the problem of an entry: refused with no gap, or a gap that the bindings
// grant now.
func (c checker) judge(result EntryResult) string {
	entry := c.table.Entries[result.Entry]
	switch {
	case entry.Gap == "" && len(result.Refused) > 0:
		return fmt.Sprintf("entry %d (%s): %d refused", result.Entry+1, entry.Title(),
			len(result.Refused))
	case entry.Gap != "" && len(result.Refused) == 0:
		return fmt.Sprintf("entry %d (%s): the bindings grant it now, so remove its gap %q",
			result.Entry+1, entry.Title(), entry.Gap)
	}
	return ""
}
