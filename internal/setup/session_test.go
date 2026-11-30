package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/statik/site-reliability-clanker/internal/awssso"
)

// fakeKeys stands in for a sign-in with keys. Each renewal gives new keys. After endAfter
// retrievals the sign-in ends until renew; zero never ends it.
type fakeKeys struct {
	mu          sync.Mutex
	number      int
	retrievals  int
	endAfter    int
	ended       bool
	invalidated int
}

// Invalidate drops the held keys: the next ones are new.
func (k *fakeKeys) Invalidate() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.number++
	k.invalidated++
}

func (k *fakeKeys) Retrieve(context.Context) (aws.Credentials, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.retrievals++
	if k.endAfter > 0 && k.retrievals == k.endAfter {
		k.ended = true
	}
	if k.ended {
		return aws.Credentials{}, awssso.ErrSignInEnded
	}
	return fakeCredentials(k.number), nil
}

// renew is a new sign-in of the person.
func (k *fakeKeys) renew() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.number++
	k.ended, k.endAfter = false, 0
}

func fakeCredentials(number int) aws.Credentials {
	return aws.Credentials{AccessKeyID: fmt.Sprintf("ASIAFIXTUREKEY%06d", number),
		SecretAccessKey: fmt.Sprintf("fixture-secret-key-%d", number),
		SessionToken:    fmt.Sprintf("fixture-session-token-%d", number)}
}

func TestAProfileGivesProgramsTheEnvironmentOfBefore(t *testing.T) {
	session := AWS{Profile: "team/operator", Region: "us-west-2"}
	base := []string{"PATH=/bin", "AWS_ACCESS_KEY_ID=ASIASHELL", "AWS_PROFILE=other",
		"AWS_DEFAULT_REGION=eu-west-1", "HOME=/home/fixture"}
	env, err := session.environment(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=/bin", "HOME=/home/fixture", "AWS_PROFILE=team/operator",
		"AWS_REGION=us-west-2"}
	if !slices.Equal(env, want) {
		t.Errorf("environment = %q, want %q", env, want)
	}
	if cli, err := session.cliEnvironment(context.Background()); cli != nil || err != nil {
		t.Errorf("the aws program of a profile gets %q, %v; want the environment of this one",
			cli, err)
	}
	if args := session.profileArgs(); !slices.Equal(args, []string{"--profile", "team/operator"}) {
		t.Errorf("profile arguments = %q", args)
	}
}

func TestKeysReplaceTheSignInOfTheEnvironmentOfEachProgram(t *testing.T) {
	t.Setenv("AWS_PROFILE", "shell-profile")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "shell-secret")
	cli := &keysCLI{}
	session := AWS{Keys: &fakeKeys{}, Region: "us-west-2", Env: "prod", Run: cli.run}
	if _, err := session.cli(context.Background(), "ec2", "describe-vpcs"); err != nil {
		t.Fatal(err)
	}
	keys := fakeCredentials(0)
	env := cli.envs[0]
	for _, want := range []string{"AWS_ACCESS_KEY_ID=" + keys.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY=" + keys.SecretAccessKey, "AWS_SESSION_TOKEN=" + keys.SessionToken} {
		if !slices.Contains(env, want) {
			t.Errorf("the aws program lacks %s", strings.SplitN(want, "=", 2)[0])
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "AWS_PROFILE=") || entry == "AWS_SECRET_ACCESS_KEY=shell-secret" {
			t.Errorf("the aws program got %s of the shell", entry)
		}
	}
	if strings.Contains(strings.Join(cli.calls[0], " "), "--profile") {
		t.Errorf("the call names a profile: %q", cli.calls[0])
	}
	tofu, err := session.environment(context.Background(), os.Environ())
	if err != nil || !slices.Contains(tofu, "AWS_REGION=us-west-2") ||
		!slices.Contains(tofu, "AWS_SESSION_TOKEN="+keys.SessionToken) ||
		slices.ContainsFunc(tofu, func(entry string) bool {
			return strings.HasPrefix(entry, "AWS_PROFILE=")
		}) {
		t.Errorf("the environment of tofu and ops = %q, %v", tofu, err)
	}
}

func TestAnEndedSignInNeedsANewOne(t *testing.T) {
	session := AWS{Keys: &fakeKeys{endAfter: 1}, Region: "us-west-2", Env: "prod",
		Run: (&keysCLI{}).run}
	_, err := session.WhoAmI(context.Background())
	if !errors.Is(err, ErrNeedsLogin) {
		t.Fatalf("error = %v, want ErrNeedsLogin", err)
	}
	if err := (AWS{Region: "us-west-2", Env: "prod"}).Validate(); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("a session without a profile or keys: %v, want ErrNeedsLogin", err)
	}
	both := AWS{Profile: "p", Keys: &fakeKeys{}, Region: "us-west-2", Env: "prod"}
	if err := both.Validate(); err == nil {
		t.Errorf("a session with a profile and keys is valid")
	}
}

func TestTheKeysOfTheEnvironmentEndAtTheirExpiration(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	if _, found := KeysFromEnvironment(); found {
		t.Fatal("found keys in an environment without keys")
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "ASIAFIXTUREENV000001")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-environment-secret")
	t.Setenv("AWS_CREDENTIAL_EXPIRATION", "2026-11-30T10:00:00Z")
	keys, found := KeysFromEnvironment()
	if !found {
		t.Fatal("no keys found")
	}
	keys.now = func() time.Time { return time.Date(2026, 11, 30, 9, 59, 0, 0, time.UTC) }
	if _, err := keys.Retrieve(context.Background()); err != nil {
		t.Errorf("keys before their end: %v", err)
	}
	keys.now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) }
	if _, err := keys.Retrieve(context.Background()); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("keys at their end: %v, want ErrNeedsLogin", err)
	}
	if text := fmt.Sprintf("%v %+v %#v", keys, keys, keys); strings.Contains(text, "secret") ||
		strings.Contains(text, "ASIAFIXTURE") {
		t.Errorf("a text form shows the keys: %s", text)
	}
}

func TestRoleOfLeavesOutTheSessionName(t *testing.T) {
	sso := "arn:aws:sts::111122223333:assumed-role/AWSReservedSSO_Operator_0f1c/person@example.com"
	for arn, want := range map[string]string{
		sso:                                 "AWSReservedSSO_Operator_0f1c",
		"arn:aws:iam::111122223333:user/ci": "ci",
		"Operator":                          "Operator",
	} {
		if got := RoleOf(arn); got != want {
			t.Errorf("RoleOf(%q) = %q, want %q", arn, got, want)
		}
	}
}

func TestTheRedactorHidesTheKeysAndTokensOfASignIn(t *testing.T) {
	redact := newRedactor("owner@example.com")
	keys := watchedKeys{Keys: &fakeKeys{}, live: redact.live}
	held, err := keys.Retrieve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	text := redact.text(strings.Join([]string{
		"tofu: the secret " + held.SecretAccessKey + " and " + held.SessionToken,
		"AWS_SECRET_ACCESS_KEY=abc/def+ghi AWS_SESSION_TOKEN=FwoGZXIvYXdz",
		`{"SecretAccessKey": "zzz", "SessionToken":"yyy", "accessToken":"xxx"}`,
		"aws_secret_access_key = www",
		"key AKIAFIXTUREKEY000001 and " + held.AccessKeyID,
		"tag owner@example.com",
	}, "\n"))
	for _, secret := range []string{held.SecretAccessKey, held.SessionToken, "abc/def+ghi",
		"FwoGZXIvYXdz", "zzz", "yyy", "xxx", "www", "AKIAFIXTUREKEY000001", held.AccessKeyID,
		"owner@example.com"} {
		if strings.Contains(text, secret) {
			t.Errorf("the redacted text shows %s:\n%s", secret, text)
		}
	}
	for _, kept := range []string{"AWS_SECRET_ACCESS_KEY=(hidden)", `"SessionToken":"(hidden)"`,
		"tag (hidden)", "tofu: the secret (hidden) and (hidden)"} {
		if !strings.Contains(text, kept) {
			t.Errorf("the redacted text lacks %q:\n%s", kept, text)
		}
	}
}

func TestSignInEndedMatchesOnlyAnEndedSignIn(t *testing.T) {
	for text, want := range map[string]bool{
		"An error occurred (ExpiredToken) when calling the GetCallerIdentity operation":    true,
		"Error: The security token included in the request is expired":                     true,
		"Error when retrieving token from sso: Token has expired and refresh failed":       true,
		"The SSO session associated with this profile has expired or is otherwise invalid": true,
		"step 3: " + ErrNeedsLogin.Error() + ": sign in again":                             true,
		"Error: creating token: InvalidParameterValue":                                     false,
		"docker login: the registry token is not valid":                                    false,
		"tofu apply: Error: the token of the runner image is wrong":                        false,
	} {
		if got := signInEnded(errors.New(text)); got != want {
			t.Errorf("signInEnded(%q) = %v, want %v", text, got, want)
		}
	}
	if !signInEnded(fmt.Errorf("wrapped: %w", ErrNeedsLogin)) {
		t.Error("a wrapped ErrNeedsLogin is not an ended sign-in")
	}
}

// keysInput is the input of the stage with a sign-in with keys instead of the profile.
func (s *installStage) keysInput(keys Keys) InstallInput {
	in := s.input()
	in.Profile, in.Keys = "", keys
	return in
}

// checkKeysHidden fails when an output line or the error shows a key of the sign-in.
func (s *installStage) checkKeysHidden(err error, numbers ...int) {
	s.t.Helper()
	texts := slices.Clone(s.lines)
	if err != nil {
		texts = append(texts, err.Error())
	}
	for _, number := range numbers {
		keys := fakeCredentials(number)
		for _, text := range texts {
			for _, secret := range []string{keys.AccessKeyID, keys.SecretAccessKey, keys.SessionToken} {
				if strings.Contains(text, secret) {
					s.t.Errorf("the output shows a key of the sign-in: %q", text)
				}
			}
		}
	}
}

func TestInstallWithKeysGivesEachProgramTheKeysAndShowsNone(t *testing.T) {
	s := newInstallStage(t)
	_, err := s.install(s.keysInput(&fakeKeys{}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	s.checkPrivate(nil)
	s.checkKeysHidden(nil, 0)
	if log := s.file(s.awsLog); strings.Contains(log, "--profile") {
		t.Errorf("a call of the aws program names a profile:\n%s", log)
	}
	if len(s.layers.boots) != 1 || s.layers.boots[0].Keys == nil || s.layers.boots[0].Profile != "" {
		t.Errorf("the bootstrap of the layers did not get the keys: %+v", s.layers.boots)
	}
	if !slices.Contains(s.lines, "Signed in to the account 111122223333 as Operator, in us-west-2.") ||
		strings.Contains(strings.Join(s.lines, "\n"), "assumed-role/Operator/fixture") {
		t.Error("the log does not name the role alone, without the session name")
	}
}

func TestARunWaitsForANewSignInAndGoesOnWithTheStep(t *testing.T) {
	s := newInstallStage(t)
	// The sign-in ends in the middle of the run, at the 20th use of its keys.
	keys := &fakeKeys{endAfter: 20}
	report := s.report()
	signIns := 0
	report.SignIn = func(context.Context) error {
		signIns++
		keys.renew()
		return nil
	}
	s.steps = nil
	_, err := s.installer().Install(context.Background(), s.keysInput(keys), report)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if signIns != 1 || !slices.Equal(s.steps, InstallSteps) {
		t.Errorf("signed in again %d times; steps %q", signIns, s.steps)
	}
	if !slices.Contains(s.lines, "Signed in again. The step goes on.") {
		t.Error("the log does not say that the step goes on after the new sign-in")
	}
	s.checkKeysHidden(nil, 0, 1)
}

func TestAStepStartsOnlyWithASignInThatWorks(t *testing.T) {
	s := newInstallStage(t)
	keys := &fakeKeys{endAfter: 1}
	events := []string{}
	report := s.report()
	report.SignIn = func(context.Context) error {
		events = append(events, "sign-in")
		keys.renew()
		return nil
	}
	run, err := s.installer().begin(s.keysInput(keys), &report)
	if err != nil {
		t.Fatal(err)
	}
	err = run.runStep(context.Background(), report, func(ctx context.Context) error {
		events = append(events, "step")
		_, err := run.aws.retrieve(ctx)
		return err
	})
	if err != nil || !slices.Equal(events, []string{"sign-in", "step"}) {
		t.Errorf("events = %q, %v; want the new sign-in before the step, and the step once",
			events, err)
	}
}

func TestARunWithoutAWayToSignInAgainStopsAndSaysSo(t *testing.T) {
	s := newInstallStage(t)
	_, err := s.install(s.keysInput(&fakeKeys{endAfter: 20}))
	if err == nil || !strings.Contains(err.Error(), ErrNeedsLogin.Error()) ||
		!strings.Contains(err.Error(), "Sign in again, then run the installation again") {
		t.Fatalf("error = %v", err)
	}
	s.checkKeysHidden(err, 0)
}

func TestAStepThatMeetsAnExpiredTokenRunsAgainWithNewCredentials(t *testing.T) {
	keys := &fakeKeys{}
	for name, in := range map[string]func(s *installStage) InstallInput{
		"profile": func(s *installStage) InstallInput { return s.input() },
		"keys":    func(s *installStage) InstallInput { return s.keysInput(keys) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newInstallStage(t)
			t.Setenv("SRC_FIXTURE_EXPIRE", "aws ecr get-login-password")
			report := s.report()
			report.SignIn = func(context.Context) error {
				t.Error("credentials that the sign-in can renew asked the person to sign in")
				return nil
			}
			s.steps = nil
			if _, err := s.installer().Install(context.Background(), in(s), report); err != nil {
				t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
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

func TestAProfileWhoseSessionEndedWaitsForTheSignInBeforeTheStep(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_EXPIRE", "aws sts get-caller-identity")
	report := s.report()
	signIns := 0
	report.SignIn = func(context.Context) error {
		signIns++
		return nil
	}
	s.steps = nil
	if _, err := s.installer().Install(context.Background(), s.input(), report); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if signIns != 1 {
		t.Errorf("signed in again %d times, want once for the ended session of the profile",
			signIns)
	}
}

func TestASessionWithoutAProfileOrKeysRunsNoProgram(t *testing.T) {
	cli := &keysCLI{}
	session := AWS{Region: "us-west-2", Env: "prod", Run: cli.run}
	if _, err := session.cli(context.Background(), "ec2", "describe-vpcs"); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("a call without a sign-in: %v, want ErrNeedsLogin", err)
	}
	var found []string
	if err := session.query(context.Background(), "us-west-2", &found, "ec2",
		"describe-regions"); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("a query without a sign-in: %v, want ErrNeedsLogin", err)
	}
	if _, err := session.environment(context.Background(), nil); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("a program without a sign-in: %v, want ErrNeedsLogin", err)
	}
	if len(cli.calls) != 0 {
		t.Errorf("the aws program ran without a sign-in: %v", cli.calls)
	}
}

func TestAnotherFailureOfAStepDoesNotAskForASignIn(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_FAIL", "aws ecr get-login-password")
	report := s.report()
	report.SignIn = func(context.Context) error {
		t.Error("a failure that is not the end of the sign-in asked for a new sign-in")
		return nil
	}
	if _, err := s.installer().Install(context.Background(), s.input(), report); err == nil {
		t.Fatal("the run did not stop at the failure")
	}
}
