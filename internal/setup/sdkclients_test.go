package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// expiredToken is the refusal of AWS for credentials that have ended.
var expiredToken = awstest.Error{Code: "ExpiredToken",
	Message: "The security token included in the request is expired"}

func TestAnSDKCallOfASignInThatEndedNeedsANewOne(t *testing.T) {
	home := fixtureHome(t, grantedConfig)
	account := awstest.Start(t, surveyAccount())
	ctx := context.Background()
	if _, err := realSession("ended", nil).Networks(ctx, "eu-west-1"); !errors.Is(err,
		ErrNeedsLogin) {
		t.Errorf("a profile whose credential process fails: %v, want ErrNeedsLogin", err)
	}
	keys := &fakeKeys{endAfter: 1}
	_, err := realSession("", watchedKeys{Keys: keys, live: &liveSecrets{}}).Networks(ctx,
		"eu-west-1")
	if !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("keys whose sign-in ended: %v, want ErrNeedsLogin", err)
	}
	granted := realSession("granted", nil)
	if _, err := granted.Networks(ctx, "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	account.FailOnce("ec2 DescribeVpcs", expiredToken)
	if _, err := granted.Networks(ctx, "eu-west-1"); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("credentials that EC2 refuses as expired: %v, want ErrNeedsLogin", err)
	}
	if _, err := granted.Networks(ctx, "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	runs, _ := os.ReadFile(filepath.Join(home, "runs"))
	if strings.Count(string(runs), "run") != 2 {
		t.Errorf("the credential process ran %d times, want again after EC2 refused its keys",
			strings.Count(string(runs), "run"))
	}
	account.FailOnce("ec2 DescribeVpcs", awstest.Error{Code: "InvalidParameterValue",
		Message: "the credentials of the request are fine"})
	if _, err := granted.Networks(ctx, "eu-west-1"); err == nil || errors.Is(err,
		ErrNeedsLogin) {
		t.Errorf("another refusal: %v, want an error that is not ErrNeedsLogin", err)
	}
}

func TestAStepWhoseSDKCallMeetsAnExpiredTokenRunsAgain(t *testing.T) {
	keys := &fakeKeys{}
	for name, in := range map[string]func(s *installStage) InstallInput{
		"profile": func(s *installStage) InstallInput { return s.input() },
		"keys":    func(s *installStage) InstallInput { return s.keysInput(keys) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newInstallStage(t)
			report := s.report()
			report.SignIn = func(context.Context) error {
				t.Error("credentials that the sign-in can renew asked the person to sign in")
				return nil
			}
			run, err := s.installer().begin(in(s), &report)
			if err != nil {
				t.Fatal(err)
			}
			s.account.FailOnce("iam GetRole", expiredToken)
			runs := 0
			err = run.runStep(context.Background(), report, func(ctx context.Context) error {
				runs++
				_, err := run.aws.principalARN(ctx, Identity{
					Arn: "arn:aws:sts::111122223333:assumed-role/Operator/fixture"})
				return err
			})
			if err != nil || runs != 2 {
				t.Fatalf("the step ran %d times: %v", runs, err)
			}
			if !slices.ContainsFunc(s.lines, func(line string) bool {
				return strings.HasPrefix(line, "AWS refused the credentials of the step")
			}) {
				t.Error("the log does not say that the step runs again with new credentials")
			}
		})
	}
	if keys.invalidated != 1 {
		t.Errorf("the keys were dropped %d times, want once", keys.invalidated)
	}
}

func TestTheDenialOfAnSDKCallIsDecoded(t *testing.T) {
	account := awstest.Start(t, surveyAccount())
	account.Fail("ec2 DescribeVpcs", awstest.Error{Status: 403, Code: "UnauthorizedOperation",
		Message: "You are not authorized to perform this operation. Encoded authorization " +
			"failure message: " + denialtest.Encoded})
	session := AWS{Profile: "p", Region: "eu-west-1",
		SDK: NewSDK(&fakeClients{denials: denialtest.New(t)})}
	ctx := context.Background()
	_, err := session.Networks(ctx, "eu-west-1")
	if err == nil || errors.Is(err, ErrNeedsLogin) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	reasons := session.decoder(ctx).Explain(ctx, err.Error())
	if len(reasons) != 1 || !strings.Contains(reasons[0], "explicit deny: ec2:RunInstances") {
		t.Fatalf("reasons = %q", reasons)
	}
}

func TestTheRightsOfARoleThatIAMDoesNotFindAreNotKnown(t *testing.T) {
	account := surveyAccount()
	account.Roles = nil
	awstest.Start(t, account)
	_, err := AWS{Profile: "p", Region: "us-east-1", SDK: NewSDK(&fakeClients{})}.Rights(
		context.Background(), Identity{Arn: "arn:aws:sts::111122223333:assumed-role/Gone/x"})
	if err == nil || !strings.Contains(err.Error(), "find the role of") ||
		!strings.Contains(err.Error(), "NoSuchEntity") {
		t.Fatalf("err = %v", err)
	}
}

func TestEachServiceHasTheEndpointOfItsVariable(t *testing.T) {
	t.Setenv("AWS_ENDPOINT_URL", "http://127.0.0.1:1")
	t.Setenv("AWS_ENDPOINT_URL_EC2", "http://127.0.0.1:2")
	t.Setenv("AWS_ENDPOINT_URL_ELASTIC_LOAD_BALANCING_V2", "http://127.0.0.1:3")
	for id, want := range map[string]string{"EC2": "http://127.0.0.1:2",
		"Elastic Load Balancing v2": "http://127.0.0.1:3", "ECS": "http://127.0.0.1:1"} {
		if got := serviceEndpoint(id); got == nil || *got != want {
			t.Errorf("endpoint of %s = %v, want %s", id, got, want)
		}
	}
}
