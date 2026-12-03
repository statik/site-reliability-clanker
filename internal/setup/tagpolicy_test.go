package setup

import (
	"context"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// examplePolicy is an effective tag policy with made-up keys and values, in the form that
// organizations:DescribeEffectivePolicy gives it: without the operators of the policies.
const examplePolicy = `{"tags":{
	"costcenter":{"tag_key":"CostCenter","tag_value":["100","200","300*"],
		"enforced_for":["ec2:instance","kms:ALL_SUPPORTED"]},
	"owner":{"tag_value":["*@example.com"],"enforced_for":["elasticloadbalancing:targetgroup"]},
	"project":{"tag_key":"Project","tag_value":["Alpha","Beta"]},
	"color":{"tag_key":"Color","tag_value":[],"enforced_for":["dynamodb:table"]},
	"team":{"tag_key":"Team","enforced_for":["ec2:instance"]}}}`

func examplePolicyOf(t *testing.T) TagPolicy {
	t.Helper()
	rules, err := parseTagPolicy(examplePolicy)
	if err != nil {
		t.Fatal(err)
	}
	return TagPolicy{Known: true, Rules: rules}
}

func TestTheTagPolicyRefusesTheTagsThatItEnforces(t *testing.T) {
	policy := examplePolicyOf(t)
	for _, tc := range []struct {
		name             string
		tags             map[string]string
		refused, reports []string
	}{
		{name: "allowed values, a pattern, any value and a key with no rule",
			tags: map[string]string{"CostCenter": "300-west", "owner": "ops@example.com",
				"Project": "Alpha", "Team": "anything", "example:other": "anything"}},
		{name: "a value that the list does not have", tags: map[string]string{"CostCenter": "400"},
			refused: []string{"the value of the tag CostCenter", "it allows 100, 200, 300*",
				"AWS refuses it on ec2:instance, kms:ALL_SUPPORTED"}},
		{name: "a value in another case", tags: map[string]string{"owner": "ops@EXAMPLE.com"},
			refused: []string{"the value of the tag owner", "*@example.com"}},
		{name: "a value without the end of the pattern",
			tags:    map[string]string{"owner": "ops@example.co"},
			refused: []string{"the value of the tag owner"}},
		{name: "a key in another case", tags: map[string]string{"costcenter": "100"},
			refused: []string{"writes the key costcenter as CostCenter"}},
		{name: "a rule that allows no value", tags: map[string]string{"Color": "blue"},
			refused: []string{"the value of the tag Color", "it allows no value"}},
		{name: "a rule that AWS does not enforce", tags: map[string]string{"Project": "Gamma"},
			reports: []string{"the value of the tag Project", "it allows Alpha, Beta"}},
	} {
		refused, reported := policy.Check(tc.tags)
		for _, lines := range []struct {
			got, want []string
		}{{refused, tc.refused}, {reported, tc.reports}} {
			text := strings.Join(lines.got, "\n")
			if (len(lines.want) == 0) != (len(lines.got) == 0) {
				t.Errorf("%s: got %q, want lines with %q", tc.name, lines.got, lines.want)
			}
			for _, want := range lines.want {
				if !strings.Contains(text, want) {
					t.Errorf("%s: %q has no %q", tc.name, text, want)
				}
			}
			for _, value := range tc.tags {
				if strings.Contains(text, value) && !strings.Contains(examplePolicy, value) {
					t.Errorf("%s: %q shows the value %q", tc.name, text, value)
				}
			}
		}
	}
}

func TestATagPolicyThatTheWizardCannotReadIsNotKnown(t *testing.T) {
	if _, err := parseTagPolicy(`{"tags":{"owner":{"tag_value":{"@@assign":["a"]}}}}`); err == nil {
		t.Error("a policy with operators was read")
	}
}

func TestTheTagPolicyIsReadFromTheOrganization(t *testing.T) {
	account := awstest.Start(t, &awstest.Account{TagPolicy: examplePolicy})
	policy := launchSession().TagPolicy(context.Background())
	if !policy.Known || len(policy.Rules) != 5 || policy.Rules[0].Key != "Color" ||
		policy.Rules[1].Key != "CostCenter" || policy.Rules[2].Key != "owner" ||
		!policy.Rules[4].AnyValue || policy.Rules[3].AnyValue {
		t.Fatalf("policy = %+v", policy)
	}
	calls := account.Calls("organizations DescribeEffectivePolicy")
	if len(calls) != 1 || calls[0].Params.Get("PolicyType") != "TAG_POLICY" {
		t.Errorf("calls = %+v, want one read of the tag policy", calls)
	}
}

func TestAnAccountWithoutATagPolicyHasNoRules(t *testing.T) {
	for name, account := range map[string]*awstest.Account{
		"no tag policy":   {},
		"no organization": {NoOrganization: true},
	} {
		awstest.Start(t, account)
		policy := launchSession().TagPolicy(context.Background())
		if !policy.Known || len(policy.Rules) != 0 || policy.Note != "" {
			t.Errorf("%s: policy = %+v, want a known policy with no rules", name, policy)
		}
	}
}

func TestATagPolicyThatCannotBeReadSaysWhy(t *testing.T) {
	account := awstest.Start(t, &awstest.Account{TagPolicy: examplePolicy})
	account.Fail("organizations DescribeEffectivePolicy", awstest.Error{Status: 400,
		Code: "AccessDeniedException", Message: "You don't have permissions to access this " +
			"resource."})
	policy := launchSession().TagPolicy(context.Background())
	if policy.Known || len(policy.Rules) != 0 || !strings.Contains(policy.Note,
		"could not be read") || !strings.Contains(policy.Note, "AccessDeniedException") {
		t.Errorf("policy = %+v, want an unknown policy with the reason", policy)
	}
}
