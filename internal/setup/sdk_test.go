package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/statik/site-reliability-clanker/internal/awsdenial"
	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
	"github.com/statik/site-reliability-clanker/internal/awssso"
)

// fakeClients stands in for the AWS SDK in the tests: a profile has fixed keys, and STS
// answers from the table of a fakeCLI, as the aws program did, and records the call there.
// Without a fakeCLI it answers identity. No test that uses it reads the AWS configuration
// of the machine or reaches AWS.
type fakeClients struct {
	cli      *fakeCLI
	identity string
	mu       sync.Mutex
	// keys are the access key IDs that STS saw, and expire makes STS refuse the next call as
	// for credentials that have ended.
	keys   []string
	expire int
	// denials answers the IAM toolbox and DecodeAuthorizationMessage of STS.
	denials *denialtest.Server
}

// fakeProfileKey is the access key ID of each profile of fakeClients.
const fakeProfileKey = "AKIAFIXTUREPROFILE01"

func (f *fakeClients) Profile(_ context.Context, profile, region string) (aws.Config, error) {
	return aws.Config{Region: region, Credentials: credentials.NewStaticCredentialsProvider(
		fakeProfileKey, "fixture-profile-secret-of-"+profile, "")}, nil
}

func (f *fakeClients) STS(cfg aws.Config) STSAPI { return fakeSTS{clients: f, cfg: cfg} }

func (f *fakeClients) Toolbox(cfg aws.Config) awsdenial.ToolboxAPI {
	if f.denials == nil {
		return unavailable{errors.New("the fake has no IAM toolbox")}
	}
	return f.denials.Decoder().Toolbox(cfg.Region)
}

func (s fakeSTS) DecodeAuthorizationMessage(ctx context.Context,
	params *sts.DecodeAuthorizationMessageInput, optFns ...func(*sts.Options)) (
	*sts.DecodeAuthorizationMessageOutput, error) {
	if s.clients.denials == nil {
		return nil, errors.New("the fake STS decodes no message")
	}
	return s.clients.denials.Decoder().STS(s.cfg.Region).DecodeAuthorizationMessage(ctx,
		params, optFns...)
}

func (f *fakeClients) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.keys...)
}

type fakeSTS struct {
	clients *fakeClients
	cfg     aws.Config
}

func (s fakeSTS) GetCallerIdentity(ctx context.Context, _ *sts.GetCallerIdentityInput,
	_ ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	keys, err := s.cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to sign request: failed to retrieve credentials: %w", err)
	}
	f := s.clients
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, keys.AccessKeyID)
	if f.expire > 0 {
		f.expire--
		return nil, &smithy.GenericAPIError{Code: "ExpiredToken", Message: "The security token " +
			"included in the request is expired"}
	}
	answer := f.identity
	if f.cli != nil {
		f.cli.calls = append(f.cli.calls, []string{"sts", "get-caller-identity"})
		if err := f.cli.errors["sts get-caller-identity"]; err != nil {
			return nil, err
		}
		answer = f.cli.answers["sts get-caller-identity"]
	}
	var identity struct{ Account, Arn string }
	if err := json.Unmarshal([]byte(answer), &identity); err != nil {
		return nil, fmt.Errorf("the fake STS has no identity: %w", err)
	}
	return &sts.GetCallerIdentityOutput{Account: aws.String(identity.Account),
		Arn: aws.String(identity.Arn)}, nil
}

// stsStandIn answers GetCallerIdentity in the wire format of STS, for the real clients of
// the SDK. It records the access key ID of each signed request, and refuses the requests
// while expired is set.
type stsStandIn struct {
	mu      sync.Mutex
	keys    []string
	expired bool
}

var credentialPattern = regexp.MustCompile(`Credential=([A-Z0-9]+)/`)

func newSTSStandIn(t *testing.T) *stsStandIn {
	t.Helper()
	s := &stsStandIn{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if found := credentialPattern.FindStringSubmatch(r.Header.Get("Authorization")); found != nil {
			s.keys = append(s.keys, found[1])
		}
		w.Header().Set("Content-Type", "text/xml")
		if s.expired {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `<ErrorResponse><Error><Type>Sender</Type><Code>ExpiredToken</Code>`+
				`<Message>The security token included in the request is expired</Message>`+
				`</Error></ErrorResponse>`)
			return
		}
		fmt.Fprint(w, `<GetCallerIdentityResponse><GetCallerIdentityResult>`+
			`<Account>111122223333</Account><Arn>arn:aws:sts::111122223333:assumed-role/`+
			`Operator/someone</Arn><UserId>AROAFIXTURE:someone</UserId>`+
			`</GetCallerIdentityResult></GetCallerIdentityResponse>`)
	}))
	t.Cleanup(server.Close)
	// Every service of the SDK goes to the stand-in, so that no call of a test reaches AWS.
	t.Setenv("AWS_ENDPOINT_URL", server.URL)
	t.Setenv("AWS_ENDPOINT_URL_STS", server.URL)
	return s
}

func (s *stsStandIn) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.keys...)
}

// fixtureHome is an empty home with an AWS configuration, and no AWS variable of the
// shell. A credential process of a profile prints the keys and counts its runs.
func fixtureHome(t *testing.T, config string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_CONFIG_FILE",
		"AWS_SHARED_CREDENTIALS_FILE", "AWS_REGION", "AWS_DEFAULT_REGION"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	if err := os.MkdirAll(filepath.Join(home, ".aws"), 0o700); err != nil {
		t.Fatal(err)
	}
	config = strings.ReplaceAll(config, "HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".aws", "config"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	process := `#!/bin/sh
echo run >>"$(dirname "$0")/runs"
echo '{"Version":1,"AccessKeyId":"ASIAFIXTUREPROCESS01",' \
  '"SecretAccessKey":"fixture-process-secret","SessionToken":"fixture-process-session",' \
  '"Expiration":"` + end + `"}'
`
	failing := "#!/bin/sh\necho 'the session of the tool has ended' >&2\nexit 1\n"
	for name, body := range map[string]string{"process": process, "failing": failing} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// grantedConfig has a profile in the form that Granted writes, a profile whose tool fails,
// and a profile of IAM Identity Center.
const grantedConfig = `[profile granted]
credential_process = HOME/process
granted_sso_start_url = https://example.awsapps.com/start
granted_sso_region = us-east-1

[profile ended]
credential_process = HOME/failing

[sso-session team]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile portal]
sso_session = team
sso_account_id = 111122223333
sso_role_name = Operator
`

func realSession(profile string, keys Keys) AWS {
	return AWS{Profile: profile, Keys: keys, Region: "us-west-2", Env: "prod",
		SDK: NewSDK(nil)}
}

func TestAProfileOfGrantedSignsInOnceAndWinsOverTheKeysOfTheEnvironment(t *testing.T) {
	home := fixtureHome(t, grantedConfig)
	stand := newSTSStandIn(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAFIXTURESHELL0001")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-shell-secret")
	session := realSession("granted", nil)
	for range 2 {
		identity, err := session.WhoAmI(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if identity.Account != "111122223333" || RoleOf(identity.Arn) != "Operator" {
			t.Fatalf("identity = %+v", identity)
		}
	}
	if keys := stand.seen(); len(keys) != 2 || keys[0] != "ASIAFIXTUREPROCESS01" {
		t.Errorf("STS saw the keys %v, want those of the credential process", keys)
	}
	runs, _ := os.ReadFile(filepath.Join(home, "runs"))
	if strings.Count(string(runs), "run") != 1 {
		t.Errorf("the credential process ran %d times for two calls, want once",
			strings.Count(string(runs), "run"))
	}
}

func TestAProfileWhoseSignInEndedNeedsANewOne(t *testing.T) {
	home := fixtureHome(t, grantedConfig)
	stand := newSTSStandIn(t)
	_, err := realSession("ended", nil).WhoAmI(context.Background())
	if !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("a credential process that fails: %v, want ErrNeedsLogin", err)
	}
	// The token of the portal ended an hour ago, and there is no refresh token.
	cache := filepath.Join(home, ".aws", "sso", "cache")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	token := fmt.Sprintf(`{"startUrl":"https://example.awsapps.com/start","region":"us-east-1",`+
		`"accessToken":"fixture-ended-token","expiresAt":"%s"}`,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	path := awssso.CachePath(home, awssso.Portal{StartURL: "https://example.awsapps.com/start",
		Session: "team"})
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = realSession("portal", nil).WhoAmI(context.Background())
	if !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("a profile of the portal without a token that lasts: %v, want ErrNeedsLogin", err)
	}
	session := realSession("granted", nil)
	stand.mu.Lock()
	stand.expired = true
	stand.mu.Unlock()
	if _, err := session.WhoAmI(context.Background()); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("credentials that STS refuses as expired: %v, want ErrNeedsLogin", err)
	}
	stand.mu.Lock()
	stand.expired = false
	stand.mu.Unlock()
	if _, err := session.WhoAmI(context.Background()); err != nil {
		t.Fatal(err)
	}
	runs, _ := os.ReadFile(filepath.Join(home, "runs"))
	if strings.Count(string(runs), "run") != 2 {
		t.Errorf("the credential process ran %d times, want again after STS refused its keys",
			strings.Count(string(runs), "run"))
	}
}

func TestASignInWithKeysSignsTheCallsOfTheSDKWithThem(t *testing.T) {
	fixtureHome(t, "")
	stand := newSTSStandIn(t)
	keys := &fakeKeys{}
	session := realSession("", watchedKeys{Keys: keys, live: &liveSecrets{}})
	if _, err := session.WhoAmI(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seen := stand.seen(); len(seen) != 1 || seen[0] != fakeCredentials(0).AccessKeyID {
		t.Errorf("STS saw %v, want the keys of the sign-in through AWS_ENDPOINT_URL_STS", seen)
	}
	keys.endAfter = keys.retrievals + 1
	if _, err := session.WhoAmI(context.Background()); !errors.Is(err, ErrNeedsLogin) {
		t.Errorf("an ended sign-in with keys: %v, want ErrNeedsLogin", err)
	}
}

// The real clients read the reasons of denials with the keys of the sign-in, at the
// endpoints that the environment names, in the region of the console link or else of the
// session.
func TestTheDecoderOfASessionReadsTheReasonsWithTheRealClients(t *testing.T) {
	fixtureHome(t, "")
	standIn := denialtest.New(t)
	t.Setenv("AWS_ENDPOINT_URL_IAM_TOOLBOX", standIn.URL)
	t.Setenv("AWS_ENDPOINT_URL_STS", standIn.URL)
	session := realSession("", watchedKeys{Keys: &fakeKeys{}, live: &liveSecrets{}})
	ctx := context.Background()
	reasons := session.decoder(ctx).Explain(ctx, denialtest.TagRoleError+"\n"+
		denialtest.EncodedError)
	if len(reasons) != 2 || !strings.Contains(reasons[0], "explicit deny: iam:TagRole") ||
		!strings.Contains(reasons[1], "explicit deny: ec2:RunInstances") {
		t.Fatalf("reasons = %q", reasons)
	}
	want := []string{"details " + denialtest.TagRoleID + " us-east-1", "decode us-west-2"}
	if calls := standIn.Recorded(); !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	without := AWS{Profile: "team/operator", Region: "us-west-2"}
	reasons = without.decoder(ctx).Explain(ctx, denialtest.TagRoleError)
	if len(reasons) != 1 || !strings.Contains(reasons[0], "no clients of the AWS SDK") {
		t.Errorf("reasons without the SDK = %q, want one line that says why", reasons)
	}
}

func TestASessionWithoutTheSDKMakesNoCall(t *testing.T) {
	session := AWS{Profile: "team/operator", Region: "us-west-2", Env: "prod"}
	if _, err := session.WhoAmI(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "no clients of the AWS SDK") {
		t.Fatalf("error = %v", err)
	}
}
