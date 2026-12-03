package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/organizations"
	orgtypes "github.com/aws/aws-sdk-go-v2/service/organizations/types"
)

// TagRule is the rule of the effective tag policy of the account for one tag key.
type TagRule struct {
	// Key is the key in the case that the policy requires.
	Key string `json:"key"`
	// Values are the values that the policy allows: each one a value, or a pattern with
	// one "*" that stands for any text. AnyValue says that the policy names no values and
	// so allows each one. An empty list without AnyValue allows no value.
	Values   []string `json:"values"`
	AnyValue bool     `json:"any_value"`
	// EnforcedFor are the resource types, such as ec2:instance, for which AWS refuses a
	// key in another case or a value that the rule does not allow. Without one, AWS
	// accepts such a tag and only reports the resource as noncompliant.
	EnforcedFor []string `json:"enforced_for"`
}

// TagPolicy is what the wizard knows of the effective tag policy of the account. AWS
// Organizations merges the tag policies of the organization into one for each account.
type TagPolicy struct {
	// Known says that the policy was read. An account in no organization, or with no tag
	// policy, has a known policy with no rules.
	Known bool      `json:"known"`
	Rules []TagRule `json:"rules"`
	// Note says why the policy is not known.
	Note string `json:"note,omitempty"`
}

// TagPolicy reads the effective tag policy of the account. It never fails: a policy that
// cannot be read, such as without the right organizations:DescribeEffectivePolicy, is not
// known, and its note says why. No note holds a value of a tag.
func (a AWS) TagPolicy(ctx context.Context) TagPolicy {
	client, err := sdkClient(ctx, a, "", newOrganizations)
	if err != nil {
		return unknownTagPolicy(err)
	}
	answer, err := client.DescribeEffectivePolicy(ctx, &organizations.DescribeEffectivePolicyInput{
		PolicyType: orgtypes.EffectivePolicyTypeTagPolicy})
	switch code := apiCode(err); {
	case code == "AWSOrganizationsNotInUseException", code == "EffectivePolicyNotFoundException":
		return TagPolicy{Known: true, Rules: []TagRule{}}
	case err != nil:
		return unknownTagPolicy(a.sdkFailure(err))
	case answer.EffectivePolicy == nil:
		return TagPolicy{Known: true, Rules: []TagRule{}}
	}
	rules, err := parseTagPolicy(aws.ToString(answer.EffectivePolicy.PolicyContent))
	if err != nil {
		return unknownTagPolicy(err)
	}
	return TagPolicy{Known: true, Rules: rules}
}

// unknownTagPolicy is a policy that could not be read, with the reason.
func unknownTagPolicy(err error) TagPolicy {
	return TagPolicy{Rules: []TagRule{}, Note: "the tag policy of the organization could not " +
		"be read, so the values of the tags are checked with the dry run of a launch only: " +
		err.Error()}
}

// parseTagPolicy reads the content of an effective tag policy: the rules by policy key,
// each one with the key, the values and the resource types that enforce it. A rule with no
// tag_key requires the policy key in lower case.
func parseTagPolicy(content string) ([]TagRule, error) {
	var policy struct {
		Tags map[string]struct {
			TagKey      string    `json:"tag_key"`
			TagValue    *[]string `json:"tag_value"`
			EnforcedFor []string  `json:"enforced_for"`
		} `json:"tags"`
	}
	if err := json.Unmarshal([]byte(content), &policy); err != nil {
		return nil, fmt.Errorf("the effective tag policy has a form that the wizard does not "+
			"read: %w", err)
	}
	rules := []TagRule{}
	for _, name := range slices.Sorted(maps.Keys(policy.Tags)) {
		entry := policy.Tags[name]
		rule := TagRule{Key: entry.TagKey, Values: []string{}, AnyValue: entry.TagValue == nil,
			EnforcedFor: slices.Clone(entry.EnforcedFor)}
		if rule.Key == "" {
			rule.Key = strings.ToLower(name)
		}
		if entry.TagValue != nil {
			rule.Values = slices.Clone(*entry.TagValue)
		}
		if rule.EnforcedFor == nil {
			rule.EnforcedFor = []string{}
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

// ruleOf returns the rule of a tag key. The policy names a key in any case.
func (p TagPolicy) ruleOf(key string) (TagRule, bool) {
	for _, rule := range p.Rules {
		if strings.EqualFold(rule.Key, key) {
			return rule, true
		}
	}
	return TagRule{}, false
}

// allows reports whether the rule allows a value.
func (r TagRule) allows(value string) bool {
	return r.AnyValue || slices.ContainsFunc(r.Values, func(allowed string) bool {
		return matches(allowed, value)
	})
}

// matches reports whether a value is an allowed value of a tag policy. A pattern has one
// "*" that stands for any text, also none. The case of the value counts.
func matches(allowed, value string) bool {
	prefix, suffix, pattern := strings.Cut(allowed, "*")
	if !pattern {
		return value == allowed
	}
	return len(value) >= len(prefix)+len(suffix) && strings.HasPrefix(value, prefix) &&
		strings.HasSuffix(value, suffix)
}

// allowed says which values the rule allows, for a message.
func (r TagRule) allowed() string {
	if len(r.Values) == 0 {
		return "it allows no value"
	}
	return "it allows " + strings.Join(r.Values, ", ") + " (* stands for any text)"
}

// Check returns why the policy refuses tags, one line for each tag that a rule enforces:
// a key in another case than the rule, or a value that the rule does not allow. reported
// are the same lines for the rules that AWS does not enforce: it accepts those tags and
// reports the resources as noncompliant. A line names the key and what the rule allows,
// never the value of a tag.
func (p TagPolicy) Check(tags map[string]string) (refused, reported []string) {
	refused, reported = []string{}, []string{}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		rule, found := p.ruleOf(key)
		problem := ""
		switch {
		case !found:
			continue
		case key != rule.Key:
			problem = fmt.Sprintf("the tag policy of the organization writes the key %s as %s",
				key, rule.Key)
		case !rule.allows(tags[key]):
			problem = fmt.Sprintf("the tag policy of the organization does not allow the "+
				"value of the tag %s: %s", key, rule.allowed())
		default:
			continue
		}
		if len(rule.EnforcedFor) == 0 {
			reported = append(reported, problem)
			continue
		}
		refused = append(refused, problem+"; AWS refuses it on "+
			strings.Join(rule.EnforcedFor, ", "))
	}
	return refused, reported
}
