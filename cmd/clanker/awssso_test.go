package main

import (
	"bufio"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/statik/site-reliability-clanker/internal/awssso"
	"github.com/statik/site-reliability-clanker/internal/awssso/ssotest"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// terminalStage is a terminal with the stand-in of IAM Identity Center, an AWS
// configuration and what the person types. Opening the page approves the code, as the
// person does in the browser.
func terminalStage(t *testing.T, config, typed string) (terminal, *strings.Builder) {
	t.Helper()
	ssotest.New(t)
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		t.Setenv(name, "")
	}
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	out := &strings.Builder{}
	return terminal{clients: awssso.NewClients, config: path,
		in: bufio.NewReader(strings.NewReader(typed)), out: out,
		open: func(address string) {
			response, err := http.Get(address)
			if err != nil {
				t.Error(err)
				return
			}
			response.Body.Close()
		}}, out
}

const oneSession = `[sso-session team]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1
`

func TestTheTerminalSignsInOnThePortalOfTheConfiguration(t *testing.T) {
	term, out := terminalStage(t, oneSession, "2\n")
	keys, again, err := signInForInstall(context.Background(), term)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	role, ok := keys.(*awssso.Role)
	if !ok || role.Account != "111122223333" || role.Name != "ReadOnly" {
		t.Fatalf("the sign-in gave %v, want the second role of the one account", keys)
	}
	printed := out.String()
	for _, want := range []string{"/device?user_code=" + ssotest.UserCode,
		"Check that the page shows the code " + ssotest.UserCode, "1. Operator", "2. ReadOnly",
		"The installer works as the role ReadOnly in the account 111122223333."} {
		if !strings.Contains(printed, want) {
			t.Errorf("the terminal does not show %q:\n%s", want, printed)
		}
	}
	for _, secret := range []string{ssotest.AccessToken, ssotest.RefreshToken, ssotest.SecretKey,
		ssotest.SessionToken, ssotest.AccountEmail} {
		if strings.Contains(printed, secret) {
			t.Errorf("the terminal shows %s", secret)
		}
	}
	credentials, err := role.Retrieve(context.Background())
	if err != nil || credentials.AccessKeyID != ssotest.KeyID {
		t.Fatalf("the role gave %s, %v", credentials.AccessKeyID, err)
	}
	if err := again(context.Background()); err != nil {
		t.Fatalf("a new sign-in failed: %v", err)
	}
}

func TestTheTerminalUsesTheKeysOfTheEnvironmentWithoutFlags(t *testing.T) {
	term, out := terminalStage(t, "", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "ASIAFIXTUREENV000001")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-environment-secret")
	keys, again, err := signInForInstall(context.Background(), term)
	if err != nil || again != nil {
		t.Fatalf("keys %v, again %v, error %v", keys, again != nil, err)
	}
	if _, ok := keys.(interface{ GoString() string }); !ok ||
		!strings.Contains(out.String(), "keys of the environment") {
		t.Errorf("the terminal did not use the keys of the environment: %s", out)
	}
}

func TestTheTerminalSaysWhatToGiveWithoutAPortal(t *testing.T) {
	term, _ := terminalStage(t, "[default]\nregion = us-west-2\n", "")
	_, _, err := signInForInstall(context.Background(), term)
	if err == nil || !strings.Contains(err.Error(), "--sso-start-url URL and --sso-region REGION") {
		t.Fatalf("error = %v", err)
	}
	term.flags = portalFlags{startURL: "http://example.awsapps.com/start", region: "us-east-1"}
	if _, _, err := signInForInstall(context.Background(), term); err == nil ||
		!strings.Contains(err.Error(), "is not the address of an AWS access portal") {
		t.Fatalf("a start URL without HTTPS: %v", err)
	}
}

func TestTheTerminalRefusesAnAnswerThatIsNotAChoice(t *testing.T) {
	for typed, want := range map[string]string{"7\n": `"7" is not one of the numbers 1 to 2`,
		"": "no role in 111122223333 chosen"} {
		term, _ := terminalStage(t, oneSession, typed)
		_, _, err := signInForInstall(context.Background(), term)
		if err == nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), "--sso-role NAME") {
			t.Errorf("typed %q: error = %v", typed, err)
		}
	}
}

func TestTheFlagsChooseThePortalTheAccountAndTheRole(t *testing.T) {
	term, out := terminalStage(t, "", "")
	term.flags = portalFlags{startURL: "https://example.awsapps.com/start", region: "us-east-1",
		account: "111122223333", role: "Operator"}
	keys, _, err := signInForInstall(context.Background(), term)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	role := keys.(*awssso.Role)
	if role.Name != "Operator" || strings.Contains(out.String(), "Choose") {
		t.Errorf("the flags did not choose: %s", out)
	}
}

// staticKeys are the keys of a sign-in for the jobs of the layers.
type staticKeys struct{}

func (staticKeys) Retrieve(context.Context) (aws.Credentials, error) {
	return aws.Credentials{AccessKeyID: "ASIAFIXTUREJOB000001", SecretAccessKey: "fixture-job-secret",
		SessionToken: "fixture-job-session"}, nil
}

func TestTheJobsOfTheLayersGetTheSignInOfTheInstaller(t *testing.T) {
	profile, err := jobEnvironment(context.Background(),
		setup.AWS{Profile: "team/operator", Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"AWS_PROFILE=team/operator", "AWS_REGION=us-west-2", "AWS_ACCESS_KEY_ID=",
		"AWS_SECRET_ACCESS_KEY=", "AWS_SESSION_TOKEN="}
	if !slices.Equal(profile, want) {
		t.Errorf("the jobs of a profile get %q, want %q", profile, want)
	}
	keys, err := jobEnvironment(context.Background(), setup.AWS{Keys: staticKeys{}, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"AWS_PROFILE=", "AWS_REGION=us-west-2", "AWS_ACCESS_KEY_ID=ASIAFIXTUREJOB000001",
		"AWS_SECRET_ACCESS_KEY=fixture-job-secret", "AWS_SESSION_TOKEN=fixture-job-session"}
	if !slices.Equal(keys, want) {
		t.Errorf("the jobs of a sign-in with keys get %q, want %q", keys, want)
	}
}

func TestInstallTakesOneSignIn(t *testing.T) {
	o := options{env: "prod", cloud: "aws", profile: "team/operator"}
	o.install.portal.startURL = "https://example.awsapps.com/start"
	if _, err := installInput(o); err == nil || !strings.Contains(err.Error(), "choose one sign-in") {
		t.Fatalf("a profile and a portal: %v", err)
	}
	o.profile = ""
	if in, err := installInput(o); err != nil || in.Profile != "" {
		t.Fatalf("a portal without a profile: %+v, %v", in, err)
	}
}
