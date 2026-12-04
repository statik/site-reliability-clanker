package permtable

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"

	"github.com/statik/site-reliability-clanker/internal/iampolicy"
)

// The IAM simulator takes only the resource of the Service Authorization Reference. A call
// that AWS authorizes on another resource, such as a path ARN of EKS (#300, #398), goes to
// the simulator in its simulated form, without the policies that decide it on its own
// resource (simulate.without of the table). The rehearsal reads those policies from IAM, as
// the account has them, and evaluates the call on its own resource: a Deny of one of them
// there refuses the call, as it refuses the call of the apply.

// leftOutCheck evaluates the calls whose simulation leaves policies out. It reads each
// policy once.
type leftOutCheck struct {
	iam   IAM
	pause Pause
	read  map[string]iampolicy.Policy
}

// leftOutRefusals returns a refusal for each request that the policies that its simulation
// leaves out deny on its own resource. When a policy cannot be read or evaluated, it also
// returns an error text, and the requests from that one on are not checked.
func (r Rehearser) leftOutRefusals(ctx context.Context, table Table,
	requests []Request) ([]Refusal, string) {
	check := leftOutCheck{iam: r.Simulator.IAM, pause: r.Simulator.Pause,
		read: map[string]iampolicy.Policy{}}
	found := []Refusal{}
	for i, request := range requests {
		if !leavesOut(request) {
			continue
		}
		result, err := check.evaluate(ctx, request)
		if err != nil {
			return found, fmt.Sprintf("the core did not check %d calls whose resource the "+
				"simulator does not take against the policies that decide them there: %s",
				leftOutCount(requests[i:]), err)
		}
		if result.Decision == iampolicy.ExplicitDeny {
			found = appendRefusal(found, leftOutRefusal(table.Entries[request.Entry], request,
				result))
		}
	}
	return found, ""
}

// leavesOut tells whether the simulation of a request leaves policies out.
func leavesOut(request Request) bool {
	return request.Simulated != nil && len(request.Simulated.Without) > 0
}

func leftOutCount(requests []Request) int {
	count := 0
	for _, request := range requests {
		if leavesOut(request) {
			count++
		}
	}
	return count
}

// evaluate decides the call of a request on its own resource with the policies that its
// simulation leaves out.
func (c leftOutCheck) evaluate(ctx context.Context, request Request) (iampolicy.Result,
	error) {
	var policies []iampolicy.Policy
	for _, arn := range request.Simulated.Without {
		policy, err := c.policy(ctx, arn)
		if err != nil {
			return iampolicy.Result{}, err
		}
		policies = append(policies, policy)
	}
	result, err := iampolicy.Evaluate(iampolicy.RolePolicies{Identity: policies},
		iampolicy.NewCall(request.Action, request.Resource, request.Context, request.Absent))
	if err != nil {
		return iampolicy.Result{}, fmt.Errorf("evaluate %s on %s: %w", request.Action,
			request.Resource, err)
	}
	return result, nil
}

// policy returns the default version of a managed policy. The role of the core reads it
// with iam:GetPolicy and iam:GetPolicyVersion.
func (c leftOutCheck) policy(ctx context.Context, arn string) (iampolicy.Policy, error) {
	if policy, found := c.read[arn]; found {
		return policy, nil
	}
	if err := ctx.Err(); err != nil {
		return iampolicy.Policy{}, fmt.Errorf("read the policy %s: %w", arn, err)
	}
	text, err := c.document(ctx, arn)
	if err != nil {
		return iampolicy.Policy{}, fmt.Errorf("read the policy %s with iam:GetPolicy and "+
			"iam:GetPolicyVersion: %w", arn, err)
	}
	policy, err := iampolicy.ParsePolicy(arn[strings.LastIndex(arn, "/")+1:], text)
	if err != nil {
		return iampolicy.Policy{}, err
	}
	c.read[arn] = policy
	return policy, nil
}

// document returns the text of the default version of a managed policy. IAM gives the text
// URL-encoded (RFC 3986).
func (c leftOutCheck) document(ctx context.Context, arn string) (string, error) {
	policy, err := retryThrottled(ctx, c.pause, func() (*iam.GetPolicyOutput, error) {
		return c.iam.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: aws.String(arn)})
	})
	if err != nil {
		return "", err
	}
	if policy.Policy == nil || policy.Policy.DefaultVersionId == nil {
		return "", fmt.Errorf("IAM gave no default version")
	}
	versionID := policy.Policy.DefaultVersionId
	version, err := retryThrottled(ctx, c.pause, func() (*iam.GetPolicyVersionOutput, error) {
		return c.iam.GetPolicyVersion(ctx, &iam.GetPolicyVersionInput{
			PolicyArn: aws.String(arn), VersionId: versionID})
	})
	if err != nil {
		return "", err
	}
	if version.PolicyVersion == nil || version.PolicyVersion.Document == nil {
		return "", fmt.Errorf("IAM gave no document for the version %s",
			aws.ToString(versionID))
	}
	return url.PathUnescape(aws.ToString(version.PolicyVersion.Document))
}

// leftOutRefusal is the refusal of a call that a policy that its simulation leaves out
// denies on its own resource.
func leftOutRefusal(entry Entry, request Request, result iampolicy.Result) Refusal {
	statements := make([]string, 0, len(result.DeniedBy))
	for _, ref := range result.DeniedBy {
		statements = append(statements, fmt.Sprintf("the statement %s of the policy %s",
			ref.Statement, ref.Policy))
	}
	by := strings.Join(statements, " and ")
	text := fmt.Sprintf("This apply would be refused: %s on %s by %s. The IAM simulator "+
		"does not take this resource, so the core evaluated the policy on it",
		request.Action, request.Resource, by)
	if len(result.Unmodeled) > 0 {
		text += fmt.Sprintf(". The decision depends on context keys that the table does not "+
			"give (%s), so AWS can decide otherwise", strings.Join(result.Unmodeled, "; "))
	}
	if entry.Gap != "" {
		text += ". The table knows this gap: " + entry.Gap
	}
	return Refusal{Action: request.Action, Resource: request.Resource, By: by, Text: text}
}
