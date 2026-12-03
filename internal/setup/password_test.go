package setup

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fake passwords of the state file of testState. No answer but that of the password
// may hold them.
const (
	testAdminPassword    = "fake-admin-pass-1"
	testApproverPassword = "fake-approver-pass-2"
	testDatabasePassword = "fake-database-pass-3"
)

// testState is a state file of the home stack as OpenTofu 1.12 writes it, with the outputs
// of the passwords and another secret output.
const testState = `{
  "version": 4,
  "terraform_version": "1.12.3",
  "serial": 7,
  "lineage": "00000000-0000-0000-0000-000000000000",
  "outputs": {
    "admin_email": {"value": "admin@src-test-env-idp.example.com", "type": "string"},
    "admin_password": {"value": "` + testAdminPassword + `", "type": "string",
      "sensitive": true},
    "approver_password": {"value": "` + testApproverPassword + `", "type": "string",
      "sensitive": true},
    "database_password": {"value": "` + testDatabasePassword + `", "type": "string",
      "sensitive": true}
  },
  "resources": [],
  "check_results": null
}`

// writeHome writes the state file of the environment test-env below root. An empty state
// writes only the directory.
func writeHome(t *testing.T, root, state string) {
	t.Helper()
	dir := filepath.Join(root, "test-env")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if state == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "home.tfstate"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
}

// checkNoPassword fails when a text holds one of the fake passwords.
func checkNoPassword(t *testing.T, where, text string) {
	t.Helper()
	for _, password := range []string{testAdminPassword, testApproverPassword,
		testDatabasePassword} {
		if strings.Contains(text, password) {
			t.Errorf("%s holds a password: %s", where, text)
		}
	}
}

func TestPasswordReadsEachUserFromTheStateOfTheHomeStack(t *testing.T) {
	root := t.TempDir()
	writeHome(t, root, testState)
	installer := &Installer{Root: root}
	for user, want := range map[string]string{"admin": testAdminPassword,
		"approver": testApproverPassword} {
		got, err := installer.Password("test-env", user)
		if err != nil || got != want {
			t.Errorf("Password(%s) = %q, %v; want %q", user, got, err, want)
		}
	}
}

func TestPasswordSaysWhatIsMissing(t *testing.T) {
	cases := []struct {
		name, env, user, state, want string
		dirOnly                      bool
	}{
		{name: "unknown user", env: "test-env", user: "database", state: testState,
			want: `the user "database" does not exist: give admin or approver`},
		{name: "no installation", env: "other-env", user: "admin", state: testState,
			want: "this machine has no installation of the environment other-env on AWS"},
		{name: "no state yet", env: "test-env", user: "admin", dirOnly: true,
			want: "has no password of the admin yet"},
		{name: "state after a removal", env: "test-env", user: "approver",
			state: `{"version":4,"outputs":{},"resources":[]}`,
			want:  "has no password of the approver yet"},
		{name: "half a state", env: "test-env", user: "admin",
			state: testState[:strings.Index(testState, testApproverPassword)+5],
			want:  "is not a state file that OpenTofu wrote"},
		{name: "not a text", env: "test-env", user: "admin",
			state: `{"outputs":{"admin_password":{"value":["` + testAdminPassword + `"]}}}`,
			want:  "the output admin_password in"},
		{name: "bad environment name", env: "Bad Name", user: "admin", state: testState,
			want: `the environment name "Bad Name" is not valid`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			state := c.state
			if c.dirOnly {
				state = ""
			}
			writeHome(t, root, state)
			got, err := (&Installer{Root: root}).Password(c.env, c.user)
			if err == nil || got != "" || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Password = %q, %v; want an error with %q", got, err, c.want)
			}
			checkNoPassword(t, "the error", err.Error())
		})
	}
}

func TestPasswordRefusesAnUnknownUserAsAMistakeOfThePerson(t *testing.T) {
	_, err := (&Installer{Root: t.TempDir()}).Password("test-env", "root")
	var mistake userError
	if !errors.As(err, &mistake) {
		t.Fatalf("err = %v, want a userError", err)
	}
}

// installedState is setup.json of a wizard that installed test-env on AWS with a sign-in on
// the access portal, from a version that still kept the command of the passwords. Its
// dashboard is an address where nothing answers: /api/state checks it.
const installedState = `{"target":"aws","env":"test-env","sign_in":"portal","region":"us-west-2",
  "account":"111122223333","installed":true,
  "result":{"dashboard_url":"http://127.0.0.1:1",
  "keycloak_url":"https://src-test-env-idp.example.com",
  "admin_email":"admin@src-test-env-idp.example.com",
  "approver_email":"approver@src-test-env-idp.example.com",
  "passwords":"cd stack && tofu output -raw admin_password","weekly_usd":12.5}}`

// restartedServer is a new start of the wizard on a data directory whose setup.json is
// saved, with the environments below root. Its sign-in on the portal ended with the last
// start.
func restartedServer(t *testing.T, saved, root string) (*Server, http.Handler) {
	t.Helper()
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "setup.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	caller := &fakeCaller{}
	server, err := New(context.Background(), Config{DataDir: data, Version: "v9.9.9",
		DashboardURL: "http://127.0.0.1:1", Clients: &fakeClients{caller: caller},
		AWSRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	return server, handler
}

func TestPasswordEndpointAnswersAfterARestartWithoutASignIn(t *testing.T) {
	root := t.TempDir()
	writeHome(t, root, testState)
	server, handler := restartedServer(t, installedState, root)
	if server.signedIn() {
		t.Fatal("the restarted wizard is signed in; the test needs a sign-in that ended")
	}
	for user, want := range map[string]string{"admin": testAdminPassword,
		"approver": testApproverPassword} {
		code, body := post(t, server, handler, "/api/aws/password", `{"user":"`+user+`"}`)
		if code != http.StatusOK || body["password"] != want || len(body) != 1 {
			t.Errorf("%s: status %d, body %v", user, code, body)
		}
	}
	code, body := post(t, server, handler, "/api/aws/password", `{"user":"database"}`)
	if code != http.StatusBadRequest ||
		!strings.Contains(body["error"].(string), "admin or approver") {
		t.Errorf("unknown user: status %d, body %v", code, body)
	}
	checkNoPassword(t, "the answer for an unknown user", body["error"].(string))
	for _, token := range []string{"", "wrong"} {
		code, body := request(t, handler, token, http.MethodPost, "/api/aws/password",
			`{"user":"admin"}`)
		if code != http.StatusUnauthorized || body["password"] != nil {
			t.Errorf("token %q: status %d, body %v", token, code, body)
		}
	}
}

func TestPasswordStaysOutOfTheStateOfTheWizard(t *testing.T) {
	root := t.TempDir()
	writeHome(t, root, testState)
	server, handler := restartedServer(t, installedState, root)
	for _, user := range []string{"admin", "approver"} {
		if code, _ := post(t, server, handler, "/api/aws/password", `{"user":"`+user+`"}`); code != 200 {
			t.Fatalf("%s: status %d", user, code)
		}
	}
	code, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	encoded, err := json.Marshal(state)
	if code != http.StatusOK || err != nil ||
		!strings.Contains(string(encoded), `"approver_email":"approver@src-test-env-idp.example.com"`) ||
		strings.Contains(string(encoded), `"passwords"`) {
		t.Fatalf("status %d, %v, state %s", code, err, encoded)
	}
	checkNoPassword(t, "/api/state", string(encoded))
	server.mu.Lock()
	err = server.save()
	server.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(server.statePath())
	if err != nil {
		t.Fatal(err)
	}
	checkNoPassword(t, "setup.json", string(saved))
}

func TestPasswordEndpointIsForAnEnvironmentOnAWS(t *testing.T) {
	root := t.TempDir()
	writeHome(t, root, testState)
	server, handler := restartedServer(t, `{"target":"local","env":"local"}`, root)
	code, body := post(t, server, handler, "/api/aws/password", `{"user":"admin"}`)
	if code != http.StatusBadRequest || body["password"] != nil {
		t.Errorf("status %d, body %v", code, body)
	}
}

func TestPasswordEndpointSaysWhenTheEnvironmentHasNoInstallation(t *testing.T) {
	server, handler := restartedServer(t, installedState, t.TempDir())
	code, body := post(t, server, handler, "/api/aws/password", `{"user":"admin"}`)
	if code != http.StatusInternalServerError ||
		!strings.Contains(body["error"].(string), "no installation of the environment test-env") {
		t.Errorf("status %d, body %v", code, body)
	}
}

// signingState is a state file of the home stack with the parameters of the core, as
// OpenTofu writes them: the signing key of the broker and another setting.
func signingState(key string) string {
	return `{"version": 4, "outputs": {}, "resources": [
  {"mode": "managed", "type": "aws_ssm_parameter", "name": "idp", "instances": [
    {"index_key": "CLANKER_SIGNING_KEY", "attributes": {"value": "not-this-one"}}]},
  {"mode": "managed", "type": "aws_ssm_parameter", "name": "core", "instances": [
    {"index_key": "CLANKER_PUBLIC_URL", "attributes": {"value": "https://core.example.com"}},
    {"index_key": "CLANKER_SIGNING_KEY", "attributes": {"value": "` + key + `"}}]}]}`
}

func TestSigningKeyReadsTheParameterOfTheCoreFromTheStateOfTheHomeStack(t *testing.T) {
	want := make([]byte, 64)
	for index := range want {
		want[index] = byte(index)
	}
	root := t.TempDir()
	writeHome(t, root, signingState(base64.StdEncoding.EncodeToString(want)))
	got, err := (&Installer{Root: root}).SigningKey("test-env")
	if err != nil || string(got) != string(want) {
		t.Errorf("SigningKey() = %x, %v", got, err)
	}
}

func TestSigningKeyRefusesAStateWithoutAGoodKey(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("short"))
	cases := map[string]struct{ state, want string }{
		"no state":     {"", "has no state of the home stack"},
		"no parameter": {testState, "has no parameter CLANKER_SIGNING_KEY yet"},
		"a short key":  {signingState(short), "not an Ed25519 key"},
		"not base64":   {signingState("not*base64"), "not an Ed25519 key"},
		"not a state":  {"{", "not a state file"},
	}
	for name, tc := range cases {
		root := t.TempDir()
		writeHome(t, root, tc.state)
		_, err := (&Installer{Root: root}).SigningKey("test-env")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
}
