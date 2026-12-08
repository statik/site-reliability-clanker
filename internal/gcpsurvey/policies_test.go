package gcpsurvey

import (
	"testing"

	"google.golang.org/api/orgpolicy/v2"
)

type rule = orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRule

func policyOf(rules ...*rule) *orgpolicy.GoogleCloudOrgpolicyV2Policy {
	return &orgpolicy.GoogleCloudOrgpolicyV2Policy{
		Spec: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpec{Rules: rules}}
}

func allow(values ...string) *rule {
	return &rule{Values: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRuleStringValues{
		AllowedValues: values}}
}

func deny(values ...string) *rule {
	return &rule{Values: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRuleStringValues{
		DeniedValues: values}}
}

func constraintNamed(t *testing.T, name string) constraint {
	t.Helper()
	for _, c := range constraints {
		if c.name == name {
			return c
		}
	}
	t.Fatalf("no constraint %s", name)
	return constraint{}
}

func TestEachConstraintSaysWhetherItBlocksThePlan(t *testing.T) {
	p := plan{project: "alpha-project", region: "us-central1"}
	cases := []struct {
		constraint string
		policy     *orgpolicy.GoogleCloudOrgpolicyV2Policy
		want       string
	}{
		{"compute.trustedImageProjects", nil, No},
		{"compute.trustedImageProjects", policyOf(allow("projects/other")), Yes},
		{"compute.trustedImageProjects", policyOf(allow("is:projects/alpha-project")), Yes},
		{"compute.trustedImageProjects", policyOf(allow("projects/cos-cloud")), Yes},
		{"compute.trustedImageProjects", policyOf(allow("is:projects/alpha-project",
			"projects/cos-cloud")), No},
		{"compute.trustedImageProjects", policyOf(&rule{AllowAll: true}), No},
		{"compute.trustedImageProjects", policyOf(deny("projects/cos-cloud")), Yes},
		{"compute.trustedImageProjects", policyOf(allow("under:organizations/1")), Check},
		{"compute.trustedImageProjects", policyOf(&rule{DenyAll: true}), Yes},
		{"compute.requireShieldedVm", policyOf(&rule{Enforce: true}), Yes},
		{"compute.requireShieldedVm", policyOf(&rule{Enforce: false}), No},
		{"gcp.resourceLocations", policyOf(allow("in:us-locations")), Check},
		{"gcp.resourceLocations", policyOf(allow("in:us-central1-locations")), No},
		{"gcp.resourceLocations", policyOf(allow("europe-west1")), Yes},
		{"gcp.resourceLocations", policyOf(deny("us-central1")), Yes},
		{"compute.vmExternalIpAccess", policyOf(&rule{DenyAll: true}), No},
		{"compute.restrictVpcPeering", policyOf(&rule{DenyAll: true}), No},
		{"compute.restrictLoadBalancerCreationForTypes", policyOf(allow("INTERNAL_TCP_UDP")), Yes},
		{"compute.restrictLoadBalancerCreationForTypes", policyOf(allow("in:INTERNAL")), No},
		{"compute.restrictLoadBalancerCreationForTypes",
			policyOf(deny("INTERNAL_HTTP_HTTPS")), Yes},
		{"gcp.restrictNonCmekServices", policyOf(deny("sqladmin.googleapis.com")), Yes},
		{"gcp.restrictNonCmekServices", policyOf(deny("bigquery.googleapis.com")), No},
		{"iam.disableServiceAccountKeyCreation", policyOf(&rule{Enforce: true}), No},
		{"run.managed.requireInvokerIam", policyOf(&rule{Enforce: true}), No},
		{"compute.requireOsLogin", policyOf(&rule{Enforce: true}), No},
		{"compute.requireOsLogin", nil, No},
		{"run.allowedVPCEgress", policyOf(allow("all-traffic")), Yes},
		{"run.allowedVPCEgress", policyOf(allow("private-ranges-only")), No},
		{"run.allowedVPCEgress", policyOf(allow("is:private-ranges-only")), No},
		{"run.allowedVPCEgress", policyOf(deny("private-ranges-only")), Yes},
		{"run.allowedVPCEgress", policyOf(&rule{DenyAll: true}), Yes},
		{"run.allowedVPCEgress", policyOf(&rule{AllowAll: true}), No},
		{"run.allowedBinaryAuthorizationPolicies", nil, No},
		{"run.allowedBinaryAuthorizationPolicies", policyOf(allow("default")), Check},
		{"run.allowedBinaryAuthorizationPolicies", policyOf(&rule{AllowAll: true}), No},
		{"gcp.restrictNonCmekServices", policyOf(deny("run.googleapis.com")), Yes},
		{"compute.requireShieldedVm", policyOf(&rule{Enforce: false,
			Condition: &orgpolicy.GoogleTypeExpr{Expression: "true"}}), Check},
	}
	for _, c := range cases {
		got := evaluate(constraintNamed(t, c.constraint), rulesOf(c.policy), p)
		if got.Blocks != c.want || got.Why == "" {
			t.Errorf("%s %s: blocks %s (%s), want %s", c.constraint, got.Effect, got.Blocks,
				got.Why, c.want)
		}
	}
}

func TestTheEffectOfAPolicyIsInWords(t *testing.T) {
	cases := map[string]*orgpolicy.GoogleCloudOrgpolicyV2Policy{
		"not set":      nil,
		"enforced":     policyOf(&rule{Enforce: true}),
		"not enforced": policyOf(&rule{}),
		"denies all":   policyOf(&rule{DenyAll: true}),
		"allows a, b":  policyOf(allow("a", "b")),
		"denies c; with conditions": policyOf(&rule{Condition: &orgpolicy.GoogleTypeExpr{}},
			deny("c")),
		"allows all; allows x; denies y": policyOf(&rule{AllowAll: true}, allow("x"), deny("y")),
	}
	for want, policy := range cases {
		if got := rulesOf(policy).effect(); got != want {
			t.Errorf("effect %q, want %q", got, want)
		}
	}
}

func TestTheSurveyReadsTheConstraintsOfTheTask(t *testing.T) {
	want := []string{"compute.trustedImageProjects", "compute.requireShieldedVm",
		"compute.requireOsLogin", "gcp.resourceLocations", "compute.vmExternalIpAccess",
		"compute.restrictVpcPeering",
		"compute.restrictLoadBalancerCreationForTypes", "gcp.restrictNonCmekServices",
		"iam.allowedPolicyMemberDomains", "iam.disableServiceAccountKeyCreation",
		"run.managed.requireInvokerIam", "run.allowedVPCEgress",
		"run.allowedBinaryAuthorizationPolicies"}
	if len(constraints) != len(want) {
		t.Fatalf("%d constraints, want %d", len(constraints), len(want))
	}
	for i, name := range want {
		if constraints[i].name != name {
			t.Errorf("constraint %d is %s, want %s", i, constraints[i].name, name)
		}
	}
}
