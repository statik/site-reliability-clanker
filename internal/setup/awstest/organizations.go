package awstest

func init() {
	register("organizations", map[string]handler{
		"DescribeEffectivePolicy": (*Account).describeEffectivePolicy,
	})
}

// describeEffectivePolicy answers the effective tag policy of the account, as AWS
// Organizations does for a member account.
func (a *Account) describeEffectivePolicy(req *request) (any, error) {
	switch {
	case req.str("PolicyType") != "TAG_POLICY":
		return nil, &Error{Code: "InvalidInputException",
			Message: "the stand-in answers the policy type TAG_POLICY only"}
	case a.NoOrganization:
		return nil, &Error{Code: "AWSOrganizationsNotInUseException",
			Message: "Your account is not a member of an organization."}
	case a.TagPolicy == "":
		return nil, &Error{Code: "EffectivePolicyNotFoundException",
			Message: "We can't find an effective policy of the specified type."}
	}
	return map[string]any{"EffectivePolicy": map[string]any{"PolicyContent": a.TagPolicy,
		"PolicyType": "TAG_POLICY", "TargetId": a.accountID()}}, nil
}
