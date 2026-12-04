package iampolicy

import (
	"slices"
	"strings"
	"testing"
)

func mustPolicy(t *testing.T, name, text string) Policy {
	t.Helper()
	policy, err := ParsePolicy(name, text)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return policy
}

const allowEverything = `{"Statement":{"Effect":"Allow","Action":"*","Resource":"*"}}`

// testRole has an inline policy, a scope policy of Deny statements and a boundary, like the
// agent roles.
func testRole(t *testing.T) RolePolicies {
	t.Helper()
	inline := mustPolicy(t, "apply", `{"Version":"2012-10-17","Statement":[
		{"Sid":"Roles","Effect":"Allow","Action":["iam:GetRole","iam:CreateRole"],
		 "Resource":"arn:aws:iam::000000000000:role/work/*"},
		{"Sid":"Ec2","Effect":"Allow","Action":"ec2:*","Resource":"*"}]}`)
	scope := mustPolicy(t, "scope", `{"Statement":[
		{"Sid":"OnlyThisCluster","Effect":"Deny","Action":"eks:Create*",
		 "NotResource":"arn:aws:eks:*:000000000000:cluster/mine"},
		{"Sid":"TagOnCreate","Effect":"Deny","Action":"iam:CreateRole","Resource":"*",
		 "Condition":{"StringNotEquals":{"aws:RequestTag/clanker_env":"test-env"}}},
		{"Sid":"Ec2OfThisEnvironment","Effect":"Deny","Action":"ec2:DeleteVpc","Resource":"*",
		 "Condition":{"StringNotEquals":{"aws:ResourceTag/clanker_env":"test-env"},
		  "BoolIfExists":{"aws:ViaAWSService":"false"}}}]}`)
	boundary := mustPolicy(t, "boundary", `{"Statement":[
		{"Sid":"Services","Effect":"Allow","Action":["iam:*","ec2:*"],"Resource":"*"}]}`)
	return RolePolicies{Identity: []Policy{inline, scope}, Boundary: &boundary}
}

// evaluate fails the test on an error of the evaluation.
func evaluate(t *testing.T, role RolePolicies, call Call) Result {
	t.Helper()
	result, err := Evaluate(role, call)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAnExplicitDenyNamesItsStatement(t *testing.T) {
	result := evaluate(t, testRole(t), NewCall("iam:CreateRole",
		"arn:aws:iam::000000000000:role/work/a",
		map[string][]string{"aws:RequestTag/clanker_env": {"other"}}, nil))
	if result.Decision != ExplicitDeny {
		t.Fatalf("decision %s, want explicitDeny", result.Decision)
	}
	want := StatementRef{Policy: "scope", Statement: "TagOnCreate"}
	if !slices.Contains(result.DeniedBy, want) {
		t.Fatalf("denied by %v, want %v", result.DeniedBy, want)
	}
	if got := result.Describe(); !strings.Contains(got, "scope / TagOnCreate") {
		t.Fatalf("describe gives %q", got)
	}
}

func TestAnAllowNeedsTheIdentityPolicyAndTheBoundary(t *testing.T) {
	role := testRole(t)
	allowed := evaluate(t, role, NewCall("iam:GetRole", "arn:aws:iam::000000000000:role/work/a",
		nil, nil))
	if allowed.Decision != Allowed {
		t.Fatalf("GetRole on a work role: %v", allowed.Decision)
	}
	outside := evaluate(t, role, NewCall("iam:GetRole",
		"arn:aws:iam::000000000000:role/aws-service-role/x", nil, nil))
	if outside.Decision != ImplicitDeny || !outside.BoundaryAllows {
		t.Fatalf("GetRole outside the path: %+v", outside)
	}
	notInBoundary := evaluate(t, RolePolicies{Identity: []Policy{mustPolicy(t, "all",
		allowEverything)}, Boundary: role.Boundary}, NewCall("s3:GetObject", "*", nil, nil))
	if notInBoundary.Decision != ImplicitDeny || notInBoundary.BoundaryAllows {
		t.Fatalf("an action outside the boundary: %+v", notInBoundary)
	}
	if !strings.Contains(notInBoundary.Describe(), "boundary") {
		t.Fatalf("the reason must name the boundary: %s", notInBoundary.Describe())
	}
}

func TestNotResourceDeniesTheStarResource(t *testing.T) {
	role := RolePolicies{Identity: []Policy{mustPolicy(t, "all", allowEverything),
		testRole(t).Identity[1]}}
	for resource, want := range map[string]Decision{
		"arn:aws:eks:us-east-1:000000000000:cluster/mine":  Allowed,
		"arn:aws:eks:us-east-1:000000000000:cluster/other": ExplicitDeny,
		"*": ExplicitDeny,
	} {
		result := evaluate(t, role, NewCall("eks:CreateCluster", resource, nil, nil))
		if result.Decision != want {
			t.Errorf("eks:CreateCluster on %s: %s, want %s", resource, result.Decision, want)
		}
	}
}

func TestAKeyThatDecidesButIsNotSetIsReported(t *testing.T) {
	direct := map[string][]string{"aws:ViaAWSService": {"false"}}
	unset := evaluate(t, testRole(t), NewCall("ec2:DeleteVpc", "arn:aws:ec2:us-east-1:0:vpc/v",
		direct, nil))
	if len(unset.Unmodeled) != 1 || !strings.Contains(unset.Unmodeled[0],
		"aws:ResourceTag/clanker_env") {
		t.Fatalf("unmodeled %v, want the resource tag", unset.Unmodeled)
	}
}

func TestAKeyDeclaredAbsentIsNotReported(t *testing.T) {
	declared := evaluate(t, testRole(t), NewCall("ec2:DeleteVpc", "arn:aws:ec2:us-east-1:0:vpc/v",
		map[string][]string{"aws:ViaAWSService": {"false"}},
		[]string{"aws:ResourceTag/clanker_env"}))
	if len(declared.Unmodeled) != 0 || declared.Decision != ExplicitDeny {
		t.Fatalf("a key declared absent: %+v", declared)
	}
}

// A condition on a key that the call sets decides alone, so the unset key does not matter.
func TestAKeyThatDoesNotDecideIsNotReported(t *testing.T) {
	tagged := evaluate(t, testRole(t), NewCall("ec2:DeleteVpc", "arn:aws:ec2:us-east-1:0:vpc/v",
		map[string][]string{"aws:ResourceTag/clanker_env": {"test-env"}}, nil))
	if len(tagged.Unmodeled) != 0 || tagged.Decision != Allowed {
		t.Fatalf("a tagged resource: %+v", tagged)
	}
}

// A statement that fails on a key that the call sets fails whatever an unset key holds.
func TestAFailingSetKeyOutweighsAnUnsetKey(t *testing.T) {
	role := RolePolicies{Identity: []Policy{mustPolicy(t, "p", `{"Statement":[
		{"Sid":"Both","Effect":"Allow","Action":"s3:GetObject","Resource":"*","Condition":{
		 "StringEquals":{"aws:RequestTag/set":"a","aws:RequestTag/unset":"b"}}}]}`)}}
	result := evaluate(t, role, NewCall("s3:GetObject", "*",
		map[string][]string{"aws:RequestTag/set": {"other"}}, nil))
	if len(result.Unmodeled) != 0 || result.Decision != ImplicitDeny {
		t.Fatalf("result %+v, want an implicit deny without an unset key", result)
	}
}

func TestConditionOperators(t *testing.T) {
	context := map[string][]string{
		"aws:tagkeys":           {"clanker_env", "Name"},
		"aws:requesttag/env":    {"test-env"},
		"aws:viaawsservice":     {"true"},
		"iam:policyarn":         {"arn:aws:iam::aws:policy/AmazonEKSClusterPolicy"},
		"aws:resourcetag/owner": {"Team-A"},
	}
	cases := []struct {
		operator, key string
		values        []string
		want          bool
	}{
		{"ForAnyValue:StringEquals", "aws:TagKeys", []string{"clanker_env"}, true},
		{"ForAnyValue:StringEquals", "aws:TagKeys", []string{"other"}, false},
		{"ForAllValues:StringEquals", "aws:TagKeys", []string{"clanker_env"}, false},
		{"ForAllValues:StringLike", "aws:TagKeys", []string{"clanker_*", "Name"}, true},
		{"ForAnyValue:StringNotEquals", "aws:TagKeys", []string{"clanker_env"}, true},
		{"StringNotEquals", "aws:RequestTag/env", []string{"test-env"}, false},
		{"StringNotEquals", "aws:RequestTag/missing", []string{"x"}, true},
		{"StringEquals", "aws:RequestTag/missing", []string{"x"}, false},
		{"StringEqualsIfExists", "aws:RequestTag/missing", []string{"x"}, true},
		{"ForAnyValue:StringEquals", "aws:TagKeys/missing", []string{"x"}, false},
		{"ForAllValues:StringEquals", "aws:TagKeys/missing", []string{"x"}, true},
		{"StringLike", "aws:RequestTag/env", []string{"test-*"}, true},
		{"StringNotLike", "aws:RequestTag/env", []string{"test-?nv"}, false},
		{"StringEqualsIgnoreCase", "aws:ResourceTag/owner", []string{"team-a"}, true},
		{"StringNotEqualsIgnoreCase", "aws:ResourceTag/owner", []string{"team-a"}, false},
		{"BoolIfExists", "aws:ViaAWSService", []string{"false"}, false},
		{"BoolIfExists", "aws:SecureTransport", []string{"false"}, true},
		{"Bool", "aws:ViaAWSService", []string{"TRUE"}, true},
		{"ArnEquals", "iam:PolicyARN", []string{"arn:aws:iam::aws:policy/AmazonEKS*"}, true},
		{"ArnNotLike", "iam:PolicyARN", []string{"arn:aws:iam::aws:policy/Admin*"}, true},
		{"Null", "aws:RequestTag/missing", []string{"true"}, true},
		{"Null", "aws:RequestTag/env", []string{"true"}, false},
		{"Null", "aws:RequestTag/env", []string{"false"}, true},
	}
	for _, c := range cases {
		got, _, err := Condition{Operator: c.operator, Key: c.key, Values: c.values}.holds(context)
		if err != nil || got != c.want {
			t.Errorf("%s %s %v: %v %v, want %v", c.operator, c.key, c.values, got, err, c.want)
		}
	}
}

func TestUnsupportedConditionsAreRefused(t *testing.T) {
	context := map[string][]string{"aws:tagkeys": {"a", "b"}, "aws:epochtime": {"1"}}
	for _, condition := range []Condition{
		{Operator: "NumericLessThan", Key: "aws:EpochTime", Values: []string{"2"}},
		{Operator: "DateGreaterThan", Key: "aws:EpochTime", Values: []string{"2"}},
		{Operator: "StringEquals", Key: "aws:TagKeys", Values: []string{"a"}},
	} {
		if _, _, err := condition.holds(context); err == nil {
			t.Errorf("%s on %s must be refused", condition.Operator, condition.Key)
		}
	}
}

func TestWildcardMatch(t *testing.T) {
	cases := []struct {
		pattern, value string
		fold, want     bool
	}{
		{"arn:aws:s3:::bucket/*", "arn:aws:s3:::bucket/env/key.tfstate", false, true},
		{"arn:aws:s3:::bucket/*", "arn:aws:s3:::bucket", false, false},
		{"arn:aws:secretsmanager:*:0:secret:rds!*", "arn:aws:secretsmanager:r:0:secret:rds!db-1",
			false, true},
		{"arn:aws:rds:*:0:pg:default.*", "arn:aws:rds:r:0:pg:defaultXpostgres17", false, false},
		{"ec2:Describe*", "EC2:DESCRIBEVPCS", true, true},
		{"ec2:Describe*", "ec2:describevpcs", false, false},
		{"iam:?etRole", "iam:GetRole", false, true},
		{"*", "*", false, true},
		{"arn:aws:eks:*:0:cluster/mine", "*", false, false},
	}
	for _, c := range cases {
		if got := wildcardMatch(c.pattern, c.value, c.fold); got != c.want {
			t.Errorf("%q against %q: %v, want %v", c.pattern, c.value, got, c.want)
		}
	}
}

// The boundary allows a change of the zone only when every name of the request is the record
// of the applications, in its normalized form.
func TestOnlyTheRecordOfTheApplicationsMayChange(t *testing.T) {
	record := `{"Statement":{"Effect":"Allow","Action":"route53:ChangeResourceRecordSets",
		"Resource":"arn:aws:route53:::hostedzone/ZTEST","Condition":{
		"ForAllValues:StringEquals":{"route53:ChangeResourceRecordSetsNormalizedRecordNames":
		"\\052.src-test-env.example.test"},
		"Null":{"route53:ChangeResourceRecordSetsNormalizedRecordNames":"false"}}}}`
	boundary := mustPolicy(t, "boundary", record)
	role := RolePolicies{Identity: []Policy{mustPolicy(t, "apply", record)}, Boundary: &boundary}
	const names = "route53:ChangeResourceRecordSetsNormalizedRecordNames"
	for _, c := range []struct {
		names []string
		want  Decision
	}{
		{[]string{`\052.src-test-env.example.test`}, Allowed},
		{[]string{`\052.src-test-env.example.test`, "src-test-env.example.test"}, ImplicitDeny},
		{[]string{`*.src-test-env.example.test`}, ImplicitDeny},
	} {
		result := evaluate(t, role, NewCall("route53:ChangeResourceRecordSets",
			"arn:aws:route53:::hostedzone/ZTEST", map[string][]string{names: c.names}, nil))
		if result.Decision != c.want {
			t.Errorf("names %v: decision %s, want %s", c.names, result.Decision, c.want)
		}
	}
}
