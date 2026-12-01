package awsdenial_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
)

func explain(t *testing.T, s *denialtest.Server, text string) []string {
	t.Helper()
	return s.Decoder().Explain(context.Background(), text)
}

func mustContain(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("the reason lacks %q:\n%s", part, text)
		}
	}
}

func mustNotContain(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) {
			t.Errorf("the reason shows %q:\n%s", part, text)
		}
	}
}

// The refusal that prompted the package: IAM allowed CreateRole and denied the TagRole that
// it checks for the tags of the new role.
func TestTheReasonOfARefusedTagCheckNamesTheStatementAndTheTags(t *testing.T) {
	s := denialtest.New(t)
	blocks := explain(t, s, denialtest.TagRoleError)
	if len(blocks) != 1 {
		t.Fatalf("Explain gave %d blocks, want 1: %q", len(blocks), blocks)
	}
	mustContain(t, blocks[0],
		"AWS refused iam:TagRole (authorization "+denialtest.TagRoleID+" in us-east-1):",
		"  allowed: iam:CreateRole on arn:aws:iam::000000000000:role/clanker-workload/test-env/"+
			"clanker-test-env-efs-csi\n  explicit deny: iam:TagRole on ",
		"    denied by statement TheTagOfTheEnvironmentStaysOnRoles of the identity-based "+
			"policy clanker-test-env-scope attached to role/clanker/"+
			"clanker-test-env-applier-20-cluster\n",
		"tags of the request (aws:RequestTag): clanker_env=test-env,",
		"tags of the resource (aws:ResourceTag): clanker_env=test-env,",
		"tags of the principal (aws:PrincipalTag): clanker_env=test-env,",
		"aws:TagKeys=[clanker_layer, clanker_ttl, clanker_env]", "aws:ViaAWSService=false")
	mustNotContain(t, blocks[0], "192.0.2.10", "SourceIp", "UserAgent", "Terraform",
		"aws:PrincipalOrgID", "ALLOW")
	if got, want := s.Recorded(), []string{"details " + denialtest.TagRoleID +
		" us-east-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestTheChecksNameTheTargetOfADenyAndTheCheckThatLacksAnAllow(t *testing.T) {
	s := denialtest.New(t)
	blocks := explain(t, s, "authorization id: "+denialtest.ChecksID)
	if len(blocks) != 1 {
		t.Fatalf("Explain gave %d blocks, want 1: %q", len(blocks), blocks)
	}
	mustContain(t, blocks[0],
		"AWS refused ec2:CreateLaunchTemplate, iam:PassRole (authorization",
		"denied by statement DenyUntaggedLaunchTemplates of the service control policy "+
			"p-example1 attached to ou/o-example/ou-example-1",
		"  implicit deny: iam:PassRole on arn:aws:iam::000000000000:role/clanker-workload/"+
			"test-env/clanker-test-env-node\n    no statement allows it in the permissions "+
			"boundary (policy types to review: permissions boundary)",
		"iam:PassedToService=ec2.amazonaws.com", "aws:RequestedRegion=us-west-2")
	mustNotContain(t, blocks[0], "192.0.2.10", "fixture-agent", "aws:PrincipalAccount",
		"statement LaunchTemplates", "PassTheNodeRole")
}

func TestABareIDIsReadInTheRegionOfTheDecoder(t *testing.T) {
	s := denialtest.New(t)
	d := s.Decoder()
	d.Region = "eu-west-1"
	d.Explain(context.Background(), "with the following authorization id: "+denialtest.ChecksID)
	if got, want := s.Recorded(), []string{"details " + denialtest.ChecksID +
		" eu-west-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestTwoRefusalsGiveTwoReasonsEachInItsRegion(t *testing.T) {
	s := denialtest.New(t)
	other := strings.ReplaceAll(strings.ReplaceAll(denialtest.TagRoleError, "us-east-1",
		"us-west-2"), denialtest.TagRoleID, denialtest.ChecksID)
	blocks := explain(t, s, denialtest.TagRoleError+"\n"+other)
	if len(blocks) != 2 || !strings.Contains(blocks[0], "iam:TagRole") ||
		!strings.Contains(blocks[1], "in us-west-2):") {
		t.Fatalf("Explain = %q, want the reason of each refusal in order", blocks)
	}
	want := []string{"details " + denialtest.TagRoleID + " us-east-1",
		"details " + denialtest.ChecksID + " us-west-2"}
	if got := s.Recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestDetailsThatAWSRecordsLateAreReadOnALaterTry(t *testing.T) {
	s := denialtest.New(t)
	s.Change(func(s *denialtest.Server) { s.Pending = 2 })
	blocks := explain(t, s, denialtest.TagRoleError)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "explicit deny: iam:TagRole") {
		t.Fatalf("Explain = %q, want the reason after three tries", blocks)
	}
	if calls := len(s.Recorded()); calls != 3 {
		t.Errorf("%d calls, want 3", calls)
	}
}

func TestDetailsThatExpiredGiveOneLineThatSaysWhy(t *testing.T) {
	s := denialtest.New(t)
	s.Change(func(s *denialtest.Server) { s.Details = map[string]string{} })
	blocks := explain(t, s, denialtest.TagRoleError)
	want := []string{"Could not read the details of authorization " + denialtest.TagRoleID +
		" in us-east-1: AWS has no such details. AWS keeps them for 24 hours in the region " +
		"of the refusal, and only the account or the organization of the refusal can read " +
		"them."}
	if !reflect.DeepEqual(blocks, want) {
		t.Fatalf("Explain = %q, want %q", blocks, want)
	}
	if calls := len(s.Recorded()); calls != 3 {
		t.Errorf("%d calls, want 3 tries", calls)
	}
}

func TestACallerWithoutThePermissionGetsOneLineThatNamesIt(t *testing.T) {
	s := denialtest.New(t)
	s.Change(func(s *denialtest.Server) { s.Denied = true })
	blocks := explain(t, s, denialtest.TagRoleError+"\n"+denialtest.EncodedError)
	want := []string{"Could not read the details of authorization " + denialtest.TagRoleID +
		" in us-east-1: the fixture role lacks the permission " +
		"iam:GetRequestAuthorizationDetails.",
		"Could not decode the encoded authorization failure message in us-east-1: the " +
			"fixture role lacks the permission sts:DecodeAuthorizationMessage."}
	if !reflect.DeepEqual(blocks, want) {
		t.Fatalf("Explain = %q, want %q", blocks, want)
	}
}

func TestDetailsThatAreNotJSONGiveOneLineWithTheError(t *testing.T) {
	s := denialtest.New(t)
	s.Change(func(s *denialtest.Server) {
		s.Details[denialtest.TagRoleID] = `{"evaluations": [{"action": `
	})
	blocks := explain(t, s, denialtest.TagRoleError)
	if len(blocks) != 1 || !strings.HasPrefix(blocks[0], "Could not read the details of "+
		"authorization "+denialtest.TagRoleID+" in us-east-1: ") ||
		strings.Contains(blocks[0], "\n") {
		t.Fatalf("Explain = %q, want one line with the error", blocks)
	}
}

func TestEveryPageOfEvaluationsIsRead(t *testing.T) {
	s := denialtest.New(t)
	s.Change(func(s *denialtest.Server) {
		s.Details[denialtest.ChecksID] = `{"evaluations": [{"action": "s3:GetObject", ` +
			`"resource": "arn:aws:s3:::b/k", "evaluatedEffect": "ALLOW"}], "policies": [], ` +
			`"requestContext": {}, "nextToken": "page-2"}`
		s.Details[denialtest.ChecksID+"#page-2"] = `{"evaluations": [{"action": ` +
			`"s3:PutObject", "resource": "arn:aws:s3:::b/k", "evaluatedEffect": ` +
			`"IMPLICIT_DENY"}], "policies": [{"type": "PERMISSIONS_BOUNDARY", "uri": ` +
			`"arn:aws:iam::000000000000:policy/boundary"}], "requestContext": ` +
			`{"aws:RequestTag/team": "platform"}}`
	})
	blocks := explain(t, s, "authorization id: "+denialtest.ChecksID)
	if len(blocks) != 1 {
		t.Fatalf("Explain = %q, want one block", blocks)
	}
	mustContain(t, blocks[0], "AWS refused s3:PutObject (", "  allowed: s3:GetObject on",
		"  implicit deny: s3:PutObject on arn:aws:s3:::b/k\n    no statement allows it in "+
			"the policies of type: permissions boundary", "team=platform")
}

func TestAnExplicitDenyWhoseStatementTheDetailsDoNotNameSaysSo(t *testing.T) {
	s := denialtest.New(t)
	s.Change(func(s *denialtest.Server) {
		s.Details[denialtest.ChecksID] = `{"evaluations": [{"action": "kms:Decrypt", ` +
			`"resource": "arn:aws:kms:us-west-2:000000000000:key/k", "evaluatedEffect": ` +
			`"EXPLICIT_DENY", "matchedPolicies": []}], "policies": [], "requestContext": {}}`
	})
	blocks := explain(t, s, "authorization id: "+denialtest.ChecksID)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "  explicit deny: kms:Decrypt on "+
		"arn:aws:kms:us-west-2:000000000000:key/k\n    a deny statement that the details do "+
		"not name") {
		t.Fatalf("Explain = %q", blocks)
	}
}

func TestAnEncodedMessageIsDecodedWithTheKeysOfItsConditions(t *testing.T) {
	s := denialtest.New(t)
	blocks := explain(t, s, denialtest.EncodedError)
	want := []string{"AWS refused ec2:RunInstances (encoded message, decoded by STS):\n" +
		"  explicit deny: ec2:RunInstances on arn:aws:ec2:us-west-2:000000000000:instance/*\n" +
		"    statement DenyLaunchWithoutOwner (deny), with conditions on " +
		"aws:RequestTag/example:owner\n" +
		"  tags of the request (aws:RequestTag): team=platform"}
	if !reflect.DeepEqual(blocks, want) {
		t.Fatalf("Explain = %q, want %q", blocks, want)
	}
}

func TestAnEncodedMessageThatSTSRefusesOrThatIsNotJSONSaysSo(t *testing.T) {
	s := denialtest.New(t)
	s.Change(func(s *denialtest.Server) {
		s.Decoded = map[string]string{denialtest.Encoded: "not json"}
	})
	blocks := explain(t, s, denialtest.EncodedError+"\nEncoded authorization failure "+
		"message: OTHER-MESSAGE")
	want := []string{"STS decoded the message, and it is not JSON: not json",
		"Could not decode the encoded authorization failure message in us-east-1: STS " +
			"says that the message is not valid."}
	if !reflect.DeepEqual(blocks, want) {
		t.Fatalf("Explain = %q, want %q", blocks, want)
	}
}

func TestARefusalWithoutAReferenceSaysSoAndOtherTextGivesNothing(t *testing.T) {
	s := denialtest.New(t)
	blocks := explain(t, s, "api error AccessDenied: User: x is not authorized to perform: "+
		"s3:PutObject because no identity-based policy allows the s3:PutObject action")
	want := []string{"AWS gave no authorization ID and no encoded message with this " +
		"refusal, so its reason cannot be read."}
	if !reflect.DeepEqual(blocks, want) {
		t.Fatalf("Explain = %q, want %q", blocks, want)
	}
	if got := explain(t, s, "Error: the network is unreachable"); got != nil {
		t.Errorf("Explain of text without a refusal = %q, want nothing", got)
	}
	if calls := s.Recorded(); len(calls) != 0 {
		t.Errorf("calls %q, want none", calls)
	}
}
