package gcpsecrets_test

import (
	"net/http"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	secretmanager "google.golang.org/api/secretmanager/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// fixtureSetting is the setting of the outputs of 00-bootstrap of the environment prod.
func fixtureSetting() gcpsecrets.Setting {
	return gcpsecrets.Setting{Project: project, Env: "prod", Name: "CLANKER_GCP_BOOTSTRAP"}
}

func service(t *testing.T, p *gcptest.Project) *secretmanager.Service {
	t.Helper()
	gcptest.Start(t, p)
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "person-token"})
	service, err := gcpsecrets.NewService(t.Context(), source, p.URL()+"/secretmanager/")
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// The person only adds a version to the secret that the home stack made: the write makes no
// secret and sets no policy, and the core then reads the value.
func TestWriteAddsAVersionThatLoadReadsAndMakesNoSecret(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{"clanker-prod-CLANKER_GCP_BOOTSTRAP": nil}}
	s := service(t, p)
	added, err := gcpsecrets.Write(t.Context(), s, fixtureSetting(), []byte(`{"a":1}`))
	if err != nil || !added {
		t.Fatalf("added %t, error %v", added, err)
	}
	settings, err := gcpsecrets.Load(t.Context(), s, project, "prod")
	if err != nil || settings["CLANKER_GCP_BOOTSTRAP"] != `{"a":1}` {
		t.Fatalf("the core reads %v, error %v", settings, err)
	}
	for _, method := range []string{"secretmanager.secrets.create",
		"secretmanager.secrets.setIamPolicy", "secretmanager.secrets.delete"} {
		if calls := p.Calls(method); len(calls) != 0 {
			t.Errorf("%s: %+v", method, calls)
		}
	}
}

// Without the secret of the home stack the write fails with what to do, and makes nothing.
func TestWriteFailsWithTheInstallWhenTheSecretDoesNotExist(t *testing.T) {
	p := &gcptest.Project{}
	_, err := gcpsecrets.Write(t.Context(), service(t, p), fixtureSetting(), []byte("v"))
	if err == nil || !strings.Contains(err.Error(), "the secret "+
		"clanker-prod-CLANKER_GCP_BOOTSTRAP does not exist in the project "+project+
		": the home stack makes it. Install the home first with `clanker install --cloud "+
		"gcp`") {
		t.Fatalf("got %v", err)
	}
	if _, found := p.Secret("clanker-prod-CLANKER_GCP_BOOTSTRAP"); found {
		t.Error("the write made the secret")
	}
}

func TestWriteAddsAVersionOnlyForAnotherValue(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-prod-CLANKER_GCP_BOOTSTRAP": []byte("old")}}
	s := service(t, p)
	for _, value := range []string{"old", "new", "new"} {
		if _, err := gcpsecrets.Write(t.Context(), s, fixtureSetting(), []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	if adds := p.Calls("secretmanager.secrets.addVersion"); len(adds) != 1 {
		t.Errorf("%d versions were added for old, new and new, want 1", len(adds))
	}
	if value, _ := p.Secret("clanker-prod-CLANKER_GCP_BOOTSTRAP"); string(value) != "new" {
		t.Errorf("the latest value is %q", value)
	}
}

func TestWriteGivesASecretWithNoVersionItsFirstVersion(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{"clanker-prod-CLANKER_GCP_BOOTSTRAP": nil}}
	added, err := gcpsecrets.Write(t.Context(), service(t, p), fixtureSetting(), []byte("v"))
	value, _ := p.Secret("clanker-prod-CLANKER_GCP_BOOTSTRAP")
	if err != nil || !added || string(value) != "v" {
		t.Fatalf("added %t, error %v, value %q", added, err, value)
	}
}

func TestWriteFailsWithTheSecretWhenSecretManagerRefusesTheVersion(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{"clanker-prod-CLANKER_GCP_BOOTSTRAP": nil}}
	s := service(t, p)
	p.Fail("secretmanager.secrets.addVersion", gcptest.Error{Status: http.StatusForbidden,
		Reason: "forbidden", Message: "Permission denied"})
	_, err := gcpsecrets.Write(t.Context(), s, fixtureSetting(), []byte("v"))
	if err == nil || !strings.Contains(err.Error(), "add a version to the secret "+
		"clanker-prod-CLANKER_GCP_BOOTSTRAP") {
		t.Fatalf("got %v", err)
	}
}

func TestWriteAndDestroyVersionsRefuseASettingThatLoadWouldNotReadBeforeAnyCall(t *testing.T) {
	cases := map[string]func(*gcpsecrets.Setting){
		"an invalid environment":    func(s *gcpsecrets.Setting) { s.Env = "Prod" },
		"a name that is no setting": func(s *gcpsecrets.Setting) { s.Name = "PATH" },
		"a lowercase name":          func(s *gcpsecrets.Setting) { s.Name = "clanker_x" },
		"no project":                func(s *gcpsecrets.Setting) { s.Project = "" },
	}
	for name, change := range cases {
		p := &gcptest.Project{}
		s := service(t, p)
		setting := fixtureSetting()
		change(&setting)
		if _, err := gcpsecrets.Write(t.Context(), s, setting, []byte("v")); err == nil {
			t.Errorf("%s: Write gave no error", name)
		}
		if _, err := gcpsecrets.DestroyVersions(t.Context(), s, setting); err == nil {
			t.Errorf("%s: DestroyVersions gave no error", name)
		}
		if calls := p.Calls(""); len(calls) != 0 {
			t.Errorf("%s: calls %+v", name, calls)
		}
	}
}

// The removal destroys the value and keeps the secret for the destroy of the home stack.
func TestDestroyVersionsLeavesTheSecretWithNoValue(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-prod-CLANKER_GCP_BOOTSTRAP": []byte("v"),
		"clanker-prod-CLANKER_ADMIN_EMAIL":   []byte("kept")}}
	s := service(t, p)
	destroyed, err := gcpsecrets.DestroyVersions(t.Context(), s, fixtureSetting())
	if err != nil || destroyed != 1 {
		t.Fatalf("destroyed %d, error %v; want 1", destroyed, err)
	}
	value, kept := p.Secret("clanker-prod-CLANKER_GCP_BOOTSTRAP")
	other, _ := p.Secret("clanker-prod-CLANKER_ADMIN_EMAIL")
	if !kept || value != nil || string(other) != "kept" {
		t.Errorf("the secret is there: %t with %q, the other one holds %q", kept, value, other)
	}
	settings, err := gcpsecrets.Load(t.Context(), s, project, "prod")
	if _, found := settings["CLANKER_GCP_BOOTSTRAP"]; err != nil || found {
		t.Errorf("the core reads %v, error %v", settings, err)
	}
}

// A second removal finds nothing to destroy, as does one where the secret is gone.
func TestDestroyVersionsDestroysNothingASecondTimeOrWithoutTheSecret(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-prod-CLANKER_GCP_BOOTSTRAP": []byte("v")}}
	s := service(t, p)
	for run, want := range []int{1, 0} {
		destroyed, err := gcpsecrets.DestroyVersions(t.Context(), s, fixtureSetting())
		if err != nil || destroyed != want {
			t.Fatalf("run %d: destroyed %d, error %v; want %d", run+1, destroyed, err, want)
		}
	}
	gone := &gcptest.Project{}
	if destroyed, err := gcpsecrets.DestroyVersions(t.Context(), service(t, gone),
		fixtureSetting()); err != nil || destroyed != 0 {
		t.Errorf("no secret: destroyed %d, error %v", destroyed, err)
	}
}

func TestDestroyVersionsFailsWithTheVersionWhenSecretManagerRefuses(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-prod-CLANKER_GCP_BOOTSTRAP": []byte("v")}}
	s := service(t, p)
	p.Fail("secretmanager.secrets.versions.destroy", gcptest.Error{Status: http.StatusForbidden,
		Reason: "forbidden", Message: "Permission denied"})
	_, err := gcpsecrets.DestroyVersions(t.Context(), s, fixtureSetting())
	if err == nil || !strings.Contains(err.Error(), "destroy the version projects/") ||
		!strings.Contains(err.Error(), "of the secret clanker-prod-CLANKER_GCP_BOOTSTRAP") {
		t.Fatalf("got %v", err)
	}
}
