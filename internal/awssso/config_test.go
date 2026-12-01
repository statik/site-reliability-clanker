package awssso

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
)

// exampleConfig has the three ways that an AWS configuration names a portal: an
// [sso-session], a profile of the older form and a profile that Granted wrote.
const exampleConfig = `# The AWS configuration of the test.
[default]
region = us-west-2

[sso-session team]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1
sso_registration_scopes = sso:account:access

[profile sandbox]
sso_session = team
sso_account_id = 111122223333
sso_role_name = Operator

[profile legacy]
sso_start_url = https://legacy.example.awsapps.com/start
SSO_Region = eu-west-1

[profile granted]
credential_process = granted credential-process --profile granted
granted_sso_start_url = https://granted.example.awsapps.com/start
granted_sso_region = us-west-2
granted_sso_account_id = 444455556666

[profile again]
granted_sso_start_url = https://example.awsapps.com/start
granted_sso_region = us-east-1

[profile no-region]
sso_start_url = https://incomplete.example.awsapps.com/start
`

func TestConfiguredFindsEachPortalOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(exampleConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	portals, err := Configured(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []Portal{
		{StartURL: "https://example.awsapps.com/start", Region: "us-east-1", Session: "team"},
		{StartURL: "https://granted.example.awsapps.com/start", Region: "us-west-2"},
		{StartURL: "https://legacy.example.awsapps.com/start", Region: "eu-west-1"},
	}
	if fmt.Sprint(portals) != fmt.Sprint(want) {
		t.Errorf("portals = %+v\nwant %+v", portals, want)
	}
}

func TestProfilesListsTheProfilesOfBothFilesOnce(t *testing.T) {
	dir := t.TempDir()
	configPath, credentialsPath := filepath.Join(dir, "config"), filepath.Join(dir, "credentials")
	if err := os.WriteFile(configPath, []byte(exampleConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := "[ci]\naws_access_key_id = AKIAFIXTURECI0000001\n\n[sandbox]\nregion = us-west-2\n"
	if err := os.WriteFile(credentialsPath, []byte(credentials), 0o600); err != nil {
		t.Fatal(err)
	}
	profiles, err := Profiles(configPath, credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "[again ci default granted legacy no-region sandbox]"
	if fmt.Sprint(profiles) != want {
		t.Errorf("profiles = %v, want %s: no sso-session, each name once", profiles, want)
	}
	if none, err := Profiles(filepath.Join(dir, "missing"), filepath.Join(dir, "none")); err != nil ||
		len(none) != 0 {
		t.Errorf("without files: %v, %v; want no profile and no error", none, err)
	}
}

func TestCredentialsPathFollowsAWSSharedCredentialsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "")
	if path, _ := CredentialsPath(); path != filepath.Join(home, ".aws", "credentials") {
		t.Errorf("path = %s, want the file in the home directory", path)
	}
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/elsewhere/credentials")
	if path, _ := CredentialsPath(); path != "/elsewhere/credentials" {
		t.Errorf("path = %s, want AWS_SHARED_CREDENTIALS_FILE", path)
	}
}

func TestConfiguredWithoutAFileFindsNone(t *testing.T) {
	portals, err := Configured(filepath.Join(t.TempDir(), "missing"))
	if err != nil || len(portals) != 0 {
		t.Fatalf("portals = %v, %v; want none and no error", portals, err)
	}
}

func TestConfigPathFollowsAWSConfigFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_CONFIG_FILE", "")
	if path, _ := ConfigPath(); path != filepath.Join(home, ".aws", "config") {
		t.Errorf("path = %s, want the file in the home directory", path)
	}
	t.Setenv("AWS_CONFIG_FILE", "/elsewhere/config")
	if path, _ := ConfigPath(); path != "/elsewhere/config" {
		t.Errorf("path = %s, want AWS_CONFIG_FILE", path)
	}
}

// refuser stands in for the OIDC API of the AWS SDK: the cached token must not need a call.
type refuser struct{}

func (refuser) CreateToken(context.Context, *ssooidc.CreateTokenInput,
	...func(*ssooidc.Options)) (*ssooidc.CreateTokenOutput, error) {
	return nil, fmt.Errorf("the cached token needed a refresh")
}

func TestSaveWritesTheCacheThatTheAWSSDKReads(t *testing.T) {
	fake := newFakeIdentityCenter()
	// The SDK reads the cache with the real clock.
	fake.now = time.Now()
	authorization, err := Begin(context.Background(), fake.clients(), Portal{
		StartURL: fakeStartURL, Region: "us-east-1", Session: "team"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := authorization.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	path, err := token.Save(home)
	if err != nil {
		t.Fatal(err)
	}
	// The AWS command line names the file after the session for an [sso-session] profile.
	want, err := func() (string, error) {
		t.Setenv("HOME", home)
		return ssocreds.StandardCachedTokenFilepath("team")
	}()
	if err != nil || path != want {
		t.Fatalf("path = %s, want %s (%v)", path, want, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the cache file has the mode %v, %v; want 0600", info.Mode(), err)
	}
	bearer, err := ssocreds.NewSSOTokenProvider(refuser{}, path).RetrieveBearerToken(
		context.Background())
	if err != nil || bearer.Value != "fake-access-1" {
		t.Fatalf("the SDK read %q, %v from the cache", bearer.Value, err)
	}
	var cached map[string]string
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &cached); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"startUrl", "region", "clientId", "clientSecret",
		"registrationExpiresAt", "refreshToken", "expiresAt"} {
		if cached[field] == "" {
			t.Errorf("the cache lacks %s, which the AWS command line needs to refresh", field)
		}
	}
	if legacy := CachePath(home, Portal{StartURL: fakeStartURL}); filepath.Base(legacy) ==
		filepath.Base(path) {
		t.Errorf("a portal without a session has the file of the session")
	}
}
