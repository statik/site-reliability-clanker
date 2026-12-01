package awsdenial

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox/document"
	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox/types"
)

// effectWords are the results of an evaluation or a check in plain words.
var effectWords = map[string]string{
	"ALLOW": "allowed", "EXPLICIT_DENY": "explicit deny", "IMPLICIT_DENY": "implicit deny",
	"NO_IMPACT": "no impact",
}

// policyWords are the types of policies in plain words.
var policyWords = map[types.PolicyType]string{
	types.PolicyTypeIdentityBasedPolicy:   "identity-based policy",
	types.PolicyTypeResourceBasedPolicy:   "resource-based policy",
	types.PolicyTypePermissionsBoundary:   "permissions boundary",
	types.PolicyTypeSessionPolicy:         "session policy",
	types.PolicyTypeServiceControlPolicy:  "service control policy",
	types.PolicyTypeResourceControlPolicy: "resource control policy",
	types.PolicyTypeVpcEndpointPolicy:     "VPC endpoint policy",
}

// checkWords are the checks of an evaluation in plain words.
var checkWords = map[types.CheckType]string{
	types.CheckTypeServiceControlPolicy:  "the service control policies",
	types.CheckTypeResourceControlPolicy: "the resource control policies",
	types.CheckTypeVpcEndpoint:           "the VPC endpoint policy",
	types.CheckTypeResource:              "the resource-based policies",
	types.CheckTypePrincipal:             "the policies of the principal",
	types.CheckTypePermissionsBoundary:   "the permissions boundary",
	types.CheckTypeSession:               "the session policies",
}

// excludedKeys are context keys that a reason never shows: they hold the address and the
// program of the person or the machine, and they do not explain a refusal of a policy.
var excludedKeys = []string{"aws:SourceIp", "aws:UserAgent"}

// requestKeys are the keys of the request context that a reason shows, besides the tags.
var requestKeys = []string{"aws:TagKeys", "aws:ViaAWSService", "aws:CalledVia",
	"aws:RequestedRegion"}

// details is a response of GetRequestAuthorizationDetails with its policies by URI.
type details struct {
	*detailsOutput
	policies map[string]types.PolicyInfo
}

// renderDetails writes the authorization details of an ID: each evaluation with its result,
// the policy and the statement that decided each denial, and the context keys that matter.
func renderDetails(id, region string, out *detailsOutput) string {
	d := details{detailsOutput: out, policies: map[string]types.PolicyInfo{}}
	for _, policy := range out.Policies {
		d.policies[aws.ToString(policy.Uri)] = policy
	}
	context := map[string]string{}
	for key, value := range out.RequestContext {
		if relevantRequestKey(key) {
			context[key] = text(value)
		}
	}
	denied, lines := []string{}, []string{}
	for _, evaluation := range out.Evaluations {
		lines = append(lines, d.evaluationLines(evaluation, context)...)
		if evaluation.EvaluatedEffect != types.EvaluatedEffectAllow {
			denied = append(denied, aws.ToString(evaluation.Action))
		}
	}
	header := fmt.Sprintf("AWS refused %s (authorization %s in %s):",
		strings.Join(slices.Compact(denied), ", "), id, region)
	if len(denied) == 0 {
		header = fmt.Sprintf("The details of authorization %s in %s show no denial:", id,
			region)
	}
	lines = append([]string{header}, lines...)
	lines = append(lines, contextLines(context)...)
	return strings.Join(lines, "\n")
}

// evaluationLines writes one evaluation: its result, and for a denial its reasons. The keys
// of the context of a denied evaluation go into context.
func (d details) evaluationLines(evaluation types.Evaluation, context map[string]string) []string {
	lines := []string{fmt.Sprintf("  %s: %s on %s",
		words(effectWords, string(evaluation.EvaluatedEffect)),
		aws.ToString(evaluation.Action), resourceOf(evaluation))}
	if evaluation.EvaluatedEffect == types.EvaluatedEffectAllow {
		return lines
	}
	for _, reason := range d.reasons(evaluation) {
		lines = append(lines, "    "+reason)
	}
	for key, value := range evaluation.Context {
		if !slices.Contains(excludedKeys, key) {
			context[key] = text(value)
		}
	}
	return lines
}

// reasons returns why an evaluation was denied. The checks of an evaluation say it best;
// a response without them has only the matched policies of the evaluation.
func (d details) reasons(evaluation types.Evaluation) []string {
	if len(evaluation.Checks) > 0 {
		return d.checkReasons(evaluation.Checks)
	}
	if evaluation.EvaluatedEffect != types.EvaluatedEffectExplicitDeny {
		return []string{d.missingAllow(evaluation.MatchedPolicies)}
	}
	if found := d.denyingStatements(evaluation.MatchedPolicies); len(found) > 0 {
		return found
	}
	return []string{"a deny statement that the details do not name"}
}

// checkReasons names each check that denied: the statements of an explicit deny, or the
// policies where an allow is missing.
func (d details) checkReasons(checks []types.Check) []string {
	reasons := []string{}
	for _, check := range checks {
		where := words(checkWords, check.CheckType)
		if target := aws.ToString(check.TargetArn); target != "" {
			where += " of " + shortARN(target)
		}
		switch check.EvaluatedEffect {
		case types.CheckEffectExplicitDeny:
			found := d.denyingStatements(check.MatchedPolicies)
			if len(found) == 0 {
				found = []string{"a deny statement in " + where}
			}
			reasons = append(reasons, found...)
		case types.CheckEffectImplicitDeny:
			reasons = append(reasons, "no statement allows it in "+where+reviewTypes(check))
		}
	}
	return reasons
}

func reviewTypes(check types.Check) string {
	names := []string{}
	for _, kind := range check.RelevantPolicyTypes {
		names = append(names, words(policyWords, kind))
	}
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	if len(names) == 0 {
		return ""
	}
	return " (policy types to review: " + strings.Join(names, ", ") + ")"
}

// denyingStatements names each statement that denied, with its policy.
func (d details) denyingStatements(matched []types.MatchedPolicy) []string {
	found := []string{}
	for _, policy := range matched {
		for _, statement := range policy.MatchedStatements {
			if statement.EvaluatedEffect != types.StatementEffectDeny {
				continue
			}
			found = append(found, fmt.Sprintf("denied by statement %s of %s",
				aws.ToString(statement.Sid), d.describe(aws.ToString(policy.Uri))))
		}
	}
	return found
}

// missingAllow names the types of the policies of the request that allowed nothing, for an
// implicit deny in a response without checks.
func (d details) missingAllow(matched []types.MatchedPolicy) string {
	allowing := map[types.PolicyType]bool{}
	for _, policy := range matched {
		for _, statement := range policy.MatchedStatements {
			if statement.EvaluatedEffect == types.StatementEffectAllow {
				allowing[d.policies[aws.ToString(policy.Uri)].Type] = true
			}
		}
	}
	missing := []string{}
	for _, policy := range d.Policies {
		if !allowing[policy.Type] {
			missing = append(missing, words(policyWords, policy.Type))
		}
	}
	missing = slices.Compact(slices.Sorted(slices.Values(missing)))
	if len(missing) == 0 {
		return "no statement allows it"
	}
	return "no statement allows it in the policies of type: " + strings.Join(missing, ", ")
}

// describe names a policy: its type, its name and what it is attached to.
func (d details) describe(uri string) string {
	policy, found := d.policies[uri]
	if !found {
		return "the policy " + uri
	}
	kind := words(policyWords, policy.Type)
	name := "the " + kind + " " + uri[strings.LastIndex(uri, "/")+1:]
	if aws.ToBool(policy.Inline) {
		name = "an inline " + kind
	}
	attached := []string{}
	for _, target := range policy.AttachedTo {
		attached = append(attached, shortARN(aws.ToString(target.Arn)))
	}
	if len(attached) == 0 {
		return name
	}
	return name + " attached to " + strings.Join(attached, ", ")
}

func relevantRequestKey(key string) bool {
	for _, prefix := range []string{"aws:RequestTag/", "aws:ResourceTag/", "aws:PrincipalTag/"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return slices.Contains(requestKeys, key)
}

func resourceOf(evaluation types.Evaluation) string {
	if resource := aws.ToString(evaluation.Resource); resource != "" {
		return resource
	}
	return "no resource"
}

// shortARN returns the resource part of an ARN, such as role/clanker/name. The account is
// in the resource of the evaluation already.
func shortARN(arn string) string {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 || parts[5] == "" {
		return arn
	}
	return parts[5]
}

// text returns a value of a context key. AWS gives each value as a string.
func text(value document.Interface) string {
	if value == nil {
		return ""
	}
	var s string
	if err := value.UnmarshalSmithyDocument(&s); err == nil {
		return s
	}
	var other any
	if err := value.UnmarshalSmithyDocument(&other); err == nil {
		return fmt.Sprint(other)
	}
	return "(a value that is not text)"
}

// tagGroups are the groups of tag keys of a context, each on its own line.
var tagGroups = []struct{ prefix, title string }{
	{"aws:RequestTag/", "tags of the request (aws:RequestTag)"},
	{"aws:ResourceTag/", "tags of the resource (aws:ResourceTag)"},
	{"aws:PrincipalTag/", "tags of the principal (aws:PrincipalTag)"},
}

// contextLines writes the context keys of a reason: one line for each group of tags, then
// one line with the other keys.
func contextLines(context map[string]string) []string {
	lines := []string{}
	rest := maps.Clone(context)
	for _, group := range tagGroups {
		pairs := []string{}
		for _, key := range slices.Sorted(maps.Keys(context)) {
			if name, found := strings.CutPrefix(key, group.prefix); found {
				pairs = append(pairs, name+"="+context[key])
				delete(rest, key)
			}
		}
		if len(pairs) > 0 {
			lines = append(lines, "  "+group.title+": "+strings.Join(pairs, ", "))
		}
	}
	pairs := []string{}
	for _, key := range slices.Sorted(maps.Keys(rest)) {
		pairs = append(pairs, key+"="+rest[key])
	}
	if len(pairs) > 0 {
		lines = append(lines, "  other context keys: "+strings.Join(pairs, ", "))
	}
	return lines
}

func words[K ~string](table map[K]string, key K) string {
	if word, found := table[key]; found {
		return word
	}
	return strings.ToLower(strings.ReplaceAll(string(key), "_", " "))
}
