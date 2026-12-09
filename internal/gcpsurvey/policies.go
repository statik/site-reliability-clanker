package gcpsurvey

import (
	"fmt"
	"slices"
	"strings"

	"google.golang.org/api/orgpolicy/v2"
)

// rules is an effective policy in the form that the checks read.
type rules struct {
	set         bool
	enforced    bool
	allowAll    bool
	denyAll     bool
	allowed     []string
	denied      []string
	conditional bool
}

// rulesOf reads the rules of an effective policy.
func rulesOf(policy *orgpolicy.GoogleCloudOrgpolicyV2Policy) rules {
	var r rules
	if policy == nil || policy.Spec == nil {
		return r
	}
	for _, rule := range policy.Spec.Rules {
		r.add(rule)
	}
	return r
}

// add takes one rule of the policy into the rules.
func (r *rules) add(rule *orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRule) {
	r.set = true
	r.enforced = r.enforced || rule.Enforce
	r.allowAll = r.allowAll || rule.AllowAll
	r.denyAll = r.denyAll || rule.DenyAll
	r.conditional = r.conditional || rule.Condition != nil
	if rule.Values != nil {
		r.allowed = append(r.allowed, rule.Values.AllowedValues...)
		r.denied = append(r.denied, rule.Values.DeniedValues...)
	}
}

// effect says what the rules do, in words.
func (r rules) effect() string {
	if !r.set {
		return "not set"
	}
	parts := []string{}
	if kind := r.kind(); kind != "" {
		parts = append(parts, kind)
	}
	if len(r.allowed) > 0 {
		parts = append(parts, "allows "+strings.Join(r.allowed, ", "))
	}
	if len(r.denied) > 0 {
		parts = append(parts, "denies "+strings.Join(r.denied, ", "))
	}
	if r.conditional {
		parts = append(parts, "with conditions")
	}
	if len(parts) == 0 {
		return "not enforced"
	}
	return strings.Join(parts, "; ")
}

// kind names a rule that is not a list of values, or returns "".
func (r rules) kind() string {
	switch {
	case r.denyAll:
		return "denies all"
	case r.allowAll:
		return "allows all"
	case r.enforced:
		return "enforced"
	}
	return ""
}

// plan is what the checks need to know of the plan.
type plan struct {
	project string
	region  string
}

// constraint is a constraint that can touch the home stack, and the check of its rules. The
// installer reads each one before it creates anything.
type constraint struct {
	name  string
	check func(r rules, p plan) (string, string)
}

// constraints are the constraints that the survey reads, in the order of the report.
var constraints = []constraint{
	{"compute.trustedImageProjects", trustedImages},
	{"compute.requireShieldedVm", shieldedVM},
	{"compute.requireOsLogin", always(No, "the VM of Keycloak sets enable-oslogin to TRUE, "+
		"and the plan opens no SSH port")},
	{"gcp.resourceLocations", locations},
	{"compute.vmExternalIpAccess", always(No, "the core, Keycloak and the runners have no "+
		"external IP")},
	{"compute.restrictVpcPeering", always(No, "Cloud SQL is reached through Private Service "+
		"Connect, not through VPC peering")},
	{"compute.restrictLoadBalancerCreationForTypes", loadBalancers},
	{"gcp.restrictNonCmekServices", cmek},
	{"iam.allowedPolicyMemberDomains", always(No, "the plan grants roles to service "+
		"accounts of the project only")},
	{"iam.disableServiceAccountKeyCreation", always(No, "the plan makes no service account "+
		"key")},
	{"run.managed.requireInvokerIam", always(No, "Keycloak runs on a VM, not on Cloud Run, so "+
		"no service needs the invoker check off; the runners are Cloud Run jobs")},
	{"run.allowedVPCEgress", runEgress},
	{"run.allowedBinaryAuthorizationPolicies", binaryAuthorization},
}

// evaluate returns the line of the report for the effective rules of a constraint.
func evaluate(c constraint, r rules, p plan) Policy {
	policy := Policy{Constraint: c.name, Effect: r.effect()}
	if !r.set {
		policy.Blocks, policy.Why = No, "no rule"
		return policy
	}
	policy.Blocks, policy.Why = c.check(r, p)
	if r.conditional && policy.Blocks == No {
		policy.Blocks = Check
		policy.Why += "; the policy has conditions on tags, which the survey does not read"
	}
	return policy
}

func always(answer, why string) func(rules, plan) (string, string) {
	return func(rules, plan) (string, string) { return answer, why }
}

// imageProjects are the projects whose images the home uses: the project itself, where the
// installer imports the image of the core, and cos-cloud, whose Container-Optimized OS is the
// boot image of the VM of Keycloak.
func imageProjects(p plan) []string {
	return []string{"projects/" + p.project, "projects/cos-cloud"}
}

// trustedImages checks that the project may use its own images and the images of
// Container-Optimized OS.
func trustedImages(r rules, p plan) (string, string) {
	needed := imageProjects(p)
	missing := []string{}
	for _, project := range needed {
		if !contains(r.allowed, project) {
			missing = append(missing, project)
		}
	}
	switch {
	case r.denyAll || containsAny(r.denied, needed):
		return Yes, "the project may not use " + strings.Join(needed, " and ") + ", where " +
			"the installer imports the image of the core and Keycloak boots"
	case r.allowAll || len(r.allowed) == 0 || len(missing) == 0:
		return No, "the project may use " + strings.Join(needed, " and ")
	case slices.ContainsFunc(r.allowed, func(v string) bool {
		return strings.HasPrefix(v, "under:")
	}):
		return Check, "the list trusts folders or organizations: check that it covers " +
			strings.Join(missing, " and ")
	}
	return Yes, "the list does not trust " + strings.Join(missing, " and ") + ", where the " +
		"installer imports the image of the core and Keycloak boots"
}

// shieldedVM: the VM of Keycloak is a Shielded VM. The image of the core has not booted as one
// yet.
func shieldedVM(r rules, _ plan) (string, string) {
	if !r.enforced {
		return No, "not enforced"
	}
	return Yes, "every VM must be a Shielded VM: Keycloak is, but the image of the core is " +
		"x86-64 and boots without UEFI, because Nanos has no network on Arm instances of " +
		"Compute Engine yet (nanovms/nanos#2209)"
}

// locations checks that the region of the plan is an allowed location.
func locations(r rules, p plan) (string, string) {
	own := []string{p.region, "in:" + p.region + "-locations"}
	switch {
	case r.denyAll || containsAny(r.denied, own):
		return Yes, "the region " + p.region + " is not an allowed location"
	case r.allowAll || len(r.allowed) == 0 || containsAny(r.allowed, own):
		return No, "the region " + p.region + " is allowed"
	case slices.ContainsFunc(r.allowed, func(v string) bool { return strings.HasPrefix(v, "in:") }):
		return Check, "the allowed locations are groups: check that they include " + p.region
	}
	return Yes, "the region " + p.region + " is not in the allowed locations"
}

// internalHTTPS is the type of the regional internal Application Load Balancer of the plan.
const internalHTTPS = "INTERNAL_HTTP_HTTPS"

// loadBalancers checks that the plan may create a regional internal Application Load
// Balancer.
func loadBalancers(r rules, _ plan) (string, string) {
	own := []string{internalHTTPS, "in:INTERNAL"}
	switch {
	case r.denyAll || containsAny(r.denied, own):
		return Yes, "the plan needs a load balancer of the type " + internalHTTPS
	case r.allowAll || len(r.allowed) == 0 || containsAny(r.allowed, own):
		return No, "the type " + internalHTTPS + " is allowed"
	}
	return Yes, "the plan needs a load balancer of the type " + internalHTTPS
}

// planServices are the services in which the plan keeps data with Google-managed keys.
var planServices = []string{"compute.googleapis.com", "sqladmin.googleapis.com",
	"storage.googleapis.com", "secretmanager.googleapis.com",
	"artifactregistry.googleapis.com", "run.googleapis.com"}

// cmek checks that no service of the plan must use a customer-managed key. The values of
// the constraint are the services that must.
func cmek(r rules, _ plan) (string, string) {
	if r.denyAll {
		return Yes, "every service must use a customer-managed key, and the plan uses " +
			"Google-managed keys"
	}
	needs := []string{}
	for _, service := range planServices {
		if contains(r.denied, service) {
			needs = append(needs, service)
		}
	}
	if len(needs) > 0 {
		return Yes, fmt.Sprintf("%s must use a customer-managed key, and the plan uses "+
			"Google-managed keys", strings.Join(needs, ", "))
	}
	return No, "no service of the plan needs a customer-managed key"
}

// runnerEgress is the VPC egress of the runner jobs, which reach the core through the
// network with Direct VPC egress and the Google APIs on their own.
const runnerEgress = "private-ranges-only"

// runEgress checks that the runner jobs may send the traffic for private ranges through
// the network with Direct VPC egress: the constraint lists the allowed settings of Cloud Run
// resources (https://cloud.google.com/resource-manager/docs/organization-policy/
// org-policy-constraints).
func runEgress(r rules, _ plan) (string, string) {
	switch {
	case r.denyAll || contains(r.denied, runnerEgress):
		return Yes, "the runner jobs need the VPC egress " + runnerEgress
	case r.allowAll || len(r.allowed) == 0 || contains(r.allowed, runnerEgress):
		return No, "the runner jobs may send the traffic for private ranges through the network"
	}
	return Yes, "the runner jobs need the VPC egress " + runnerEgress + ", and the allowed " +
		"settings are " + strings.Join(r.allowed, ", ")
}

// binaryAuthorization checks the Binary Authorization policies that Cloud Run resources may
// name. The runner jobs name none, and the constraint does not say whether it admits that.
func binaryAuthorization(r rules, _ plan) (string, string) {
	if r.allowAll {
		return No, "the runner jobs may name any policy, and they name none"
	}
	return Check, "the runner jobs name no Binary Authorization policy: check that the " +
		"constraint admits a Cloud Run job without one"
}

// contains reports whether values holds value, also with the prefix "is:".
func contains(values []string, value string) bool {
	return slices.Contains(values, value) || slices.Contains(values, "is:"+value)
}

func containsAny(values, wanted []string) bool {
	return slices.ContainsFunc(wanted, func(v string) bool { return contains(values, v) })
}
