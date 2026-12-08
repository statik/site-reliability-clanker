package gcpsecrets_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

const project = gcptest.DefaultID

func load(t *testing.T, p *gcptest.Project, env string) (map[string]string, error) {
	t.Helper()
	gcptest.Start(t, p)
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "instance-token"})
	service, err := gcpsecrets.NewService(t.Context(), source, p.URL()+"/secretmanager/")
	if err != nil {
		t.Fatal(err)
	}
	return gcpsecrets.Load(t.Context(), service, project, env)
}

func TestLoadReadsOnlyTheSecretsOfTheEnvironment(t *testing.T) {
	p := &gcptest.Project{Token: "instance-token", Secrets: map[string][]byte{
		"clanker-prod-CLANKER_ADMIN_EMAIL":   []byte("admin@example.test"),
		"clanker-prod-OPENROUTER_API_KEY":    []byte("key"),
		"clanker-prod-postgres-admin":        []byte("database password"),
		"clanker-prod-2-CLANKER_ADMIN_EMAIL": []byte("another environment"),
		"clanker-other-CLANKER_ADMIN_EMAIL":  []byte("another environment"),
		"unrelated-clanker-prod-NOTHING":     []byte("not ours"),
	}}
	settings, err := load(t, p, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if len(settings) != 2 || settings["CLANKER_ADMIN_EMAIL"] != "admin@example.test" ||
		settings["OPENROUTER_API_KEY"] != "key" {
		t.Errorf("settings: %v", settings)
	}
	lists := p.Calls("secretmanager.secrets.list")
	if len(lists) != 1 || !strings.Contains(lists[0].Path, "filter=name%3Aclanker-prod-") {
		t.Errorf("the list must filter by the name of the environment: %v", lists)
	}
	reads := p.Calls("secretmanager.secrets.versions.access")
	if len(reads) != 2 {
		t.Fatalf("%d reads, want 2", len(reads))
	}
	for _, read := range reads {
		if read.Token != "instance-token" || !strings.Contains(read.Path,
			"/secrets/clanker-prod-") || strings.Contains(read.Path, "prod-2") ||
			strings.Contains(read.Path, "postgres") {
			t.Errorf("read of %s with token %q", read.Path, read.Token)
		}
	}
}

func TestLoadFailsWithTheNameOfTheMissingSecret(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-other-CLANKER_ADMIN_EMAIL": []byte("x"), "clanker-prod-postgres-admin": []byte("x")}}
	_, err := load(t, p, "prod")
	want := "there is no secret named clanker-prod-<NAME> in the project " + project
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
	if len(p.Calls("secretmanager.secrets.versions.access")) != 0 {
		t.Error("a secret was read although the environment has no setting")
	}
}

func TestLoadRefusesASecretThatIsNotASetting(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-prod-CLANKER_ADMIN_EMAIL": []byte("x"), "clanker-prod-PATH": []byte("/tmp")}}
	_, err := load(t, p, "prod")
	if err == nil || !strings.Contains(err.Error(), "the secret clanker-prod-PATH is not a "+
		"setting of the control plane: a name starts with CLANKER_ or OPENROUTER_") {
		t.Fatalf("got %v", err)
	}
	if len(p.Calls("secretmanager.secrets.versions.access")) != 0 {
		t.Error("a secret was read although the list is wrong")
	}
}

func TestLoadSaysWhatToCheckWhenAccessIsDenied(t *testing.T) {
	denied := gcptest.Error{Status: http.StatusForbidden, Reason: "forbidden",
		Message: "Permission denied"}
	for method, want := range map[string]string{
		"secretmanager.secrets.list": "read the secrets named clanker-prod-* in the project " +
			project,
		"secretmanager.secrets.versions.access": "read the secret " +
			"clanker-prod-CLANKER_ADMIN_EMAIL in the project " + project,
	} {
		p := &gcptest.Project{Secrets: map[string][]byte{
			"clanker-prod-CLANKER_ADMIN_EMAIL": []byte("x")}}
		p.Fail(method, denied)
		_, err := load(t, p, "prod")
		if err == nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), "needs secretmanager.secrets.list on the project and "+
				"secretmanager.versions.access") {
			t.Errorf("%s: got %v", method, err)
		}
	}
}

// The home stack makes the secret of CLANKER_GCP_BOOTSTRAP with no version, so the core
// starts without that setting until the bootstrap adds it, and keeps the others.
func TestLoadLeavesOutASecretWithNoEnabledVersion(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-prod-CLANKER_GCP_BOOTSTRAP": nil,
		"clanker-prod-CLANKER_ADMIN_EMAIL":   []byte("admin@example.test")}}
	settings, err := load(t, p, "prod")
	want := map[string]string{"CLANKER_ADMIN_EMAIL": "admin@example.test"}
	if err != nil || !reflect.DeepEqual(settings, want) {
		t.Fatalf("settings %v, error %v; want %v", settings, err, want)
	}
}

// Secret Manager answers 404 for the latest version of a secret with no version at all.
func TestLoadLeavesOutASecretWhoseLatestVersionIsNotFound(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{"clanker-prod-CLANKER_GCP_BOOTSTRAP": nil}}
	p.Fail("secretmanager.secrets.versions.access", gcptest.Error{Status: http.StatusNotFound,
		Reason: "notFound", Message: "Secret Version [latest] not found."})
	settings, err := load(t, p, "prod")
	if err != nil || len(settings) != 0 {
		t.Fatalf("settings %v, error %v; want none", settings, err)
	}
}

func TestLoadRefusesAnInvalidEnvironmentBeforeAnyCall(t *testing.T) {
	for _, env := range []string{"", "ab", "Prod", "prod-", "abcdefghij-lmn", "1prod"} {
		p := &gcptest.Project{}
		if _, err := load(t, p, env); err == nil || !strings.Contains(err.Error(),
			"is not valid") {
			t.Errorf("env %q: got %v", env, err)
		}
		if len(p.Calls("")) != 0 {
			t.Errorf("env %q: a call was made", env)
		}
	}
}

func TestLoadFailsWhenSecretManagerDoesNotAnswerTheToken(t *testing.T) {
	p := &gcptest.Project{Token: "another-token", Secrets: map[string][]byte{
		"clanker-prod-CLANKER_ADMIN_EMAIL": []byte("x")}}
	if _, err := load(t, p, "prod"); err == nil || !strings.Contains(err.Error(), "invalid "+
		"authentication") {
		t.Fatalf("got %v", err)
	}
}
