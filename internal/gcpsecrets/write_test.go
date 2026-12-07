package gcpsecrets_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	secretmanager "google.golang.org/api/secretmanager/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

const reader = "serviceAccount:clanker-prod-core@" + project + ".iam.gserviceaccount.com"

// fixtureSetting is the setting of the outputs of 00-bootstrap of the environment prod.
func fixtureSetting() gcpsecrets.Setting {
	return gcpsecrets.Setting{Project: project, Region: "us-central1", Env: "prod",
		Name: "CLANKER_GCP_BOOTSTRAP", Reader: reader,
		Labels: map[string]string{"clanker_env": "prod"}}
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

func TestWriteMakesTheSecretThatLoadReadsWithOneReader(t *testing.T) {
	p := &gcptest.Project{}
	s := service(t, p)
	added, err := gcpsecrets.Write(t.Context(), s, fixtureSetting(), []byte(`{"a":1}`))
	if err != nil || !added {
		t.Fatalf("added %t, error %v", added, err)
	}
	settings, err := gcpsecrets.Load(t.Context(), s, project, "prod")
	if err != nil || settings["CLANKER_GCP_BOOTSTRAP"] != `{"a":1}` {
		t.Fatalf("the core reads %v, error %v", settings, err)
	}
	checkMadeInTheRegion(t, p)
	checkOnlyReader(t, p)
}

// checkMadeInTheRegion checks that the secret was made once, with its replica in the region
// and the labels of the setting.
func checkMadeInTheRegion(t *testing.T, p *gcptest.Project) {
	t.Helper()
	var made secretmanager.Secret
	creates := p.Calls("secretmanager.secrets.create")
	if len(creates) != 1 || json.Unmarshal(creates[0].Body, &made) != nil ||
		!strings.Contains(creates[0].Path, "secretId=clanker-prod-CLANKER_GCP_BOOTSTRAP") {
		t.Fatalf("create calls: %+v", creates)
	}
	replicas := made.Replication.UserManaged.Replicas
	if len(replicas) != 1 || replicas[0].Location != "us-central1" ||
		made.Labels["clanker_env"] != "prod" {
		t.Errorf("the secret was made with %s", creates[0].Body)
	}
}

// checkOnlyReader checks that the policy of the secret has one binding: the reader.
func checkOnlyReader(t *testing.T, p *gcptest.Project) {
	t.Helper()
	sets := p.Calls("secretmanager.secrets.setIamPolicy")
	var asked secretmanager.SetIamPolicyRequest
	if len(sets) != 1 || json.Unmarshal(sets[0].Body, &asked) != nil {
		t.Fatalf("setIamPolicy calls: %+v", sets)
	}
	want := []*secretmanager.Binding{{Role: "roles/secretmanager.secretAccessor",
		Members: []string{reader}}}
	if !reflect.DeepEqual(asked.Policy.Bindings, want) {
		t.Errorf("the policy of the secret is %s", sets[0].Body)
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

func TestWriteAddsNoVersionWhenTheReaderCannotBeSet(t *testing.T) {
	p := &gcptest.Project{}
	s := service(t, p)
	p.Fail("secretmanager.secrets.setIamPolicy", gcptest.Error{Reason: "badRequest",
		Message: "Service account clanker-prod-core does not exist."})
	_, err := gcpsecrets.Write(t.Context(), s, fixtureSetting(), []byte("v"))
	if err == nil || !strings.Contains(err.Error(), "make "+reader+" the only reader of the "+
		"secret clanker-prod-CLANKER_GCP_BOOTSTRAP") {
		t.Fatalf("got %v", err)
	}
	if adds := p.Calls("secretmanager.secrets.addVersion"); len(adds) != 0 {
		t.Errorf("a version was added: %+v", adds)
	}
}

func TestWriteFailsWithTheSecretWhenSecretManagerRefusesTheCreate(t *testing.T) {
	p := &gcptest.Project{}
	s := service(t, p)
	p.Fail("secretmanager.secrets.create", gcptest.Error{Status: http.StatusForbidden,
		Reason: "forbidden", Message: "Permission denied"})
	_, err := gcpsecrets.Write(t.Context(), s, fixtureSetting(), []byte("v"))
	if err == nil || !strings.Contains(err.Error(), "make the secret "+
		"clanker-prod-CLANKER_GCP_BOOTSTRAP in the project "+project) {
		t.Fatalf("got %v", err)
	}
}

func TestWriteAndDeleteRefuseASettingThatLoadWouldNotReadBeforeAnyCall(t *testing.T) {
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
		if _, err := gcpsecrets.Delete(t.Context(), s, setting); err == nil {
			t.Errorf("%s: Delete gave no error", name)
		}
		if calls := p.Calls(""); len(calls) != 0 {
			t.Errorf("%s: calls %+v", name, calls)
		}
	}
	for name, change := range map[string]func(*gcpsecrets.Setting){
		"no region": func(s *gcpsecrets.Setting) { s.Region = "" },
		"no reader": func(s *gcpsecrets.Setting) { s.Reader = "" },
	} {
		p := &gcptest.Project{}
		setting := fixtureSetting()
		change(&setting)
		if _, err := gcpsecrets.Write(t.Context(), service(t, p), setting, nil); err == nil {
			t.Errorf("%s: Write gave no error", name)
		}
		if calls := p.Calls(""); len(calls) != 0 {
			t.Errorf("%s: calls %+v", name, calls)
		}
	}
}

func TestDeleteRemovesTheSecretAndAcceptsOneThatIsGone(t *testing.T) {
	p := &gcptest.Project{Secrets: map[string][]byte{
		"clanker-prod-CLANKER_GCP_BOOTSTRAP": []byte("v"),
		"clanker-prod-CLANKER_ADMIN_EMAIL":   []byte("kept")}}
	s := service(t, p)
	for run, want := range []bool{true, false} {
		deleted, err := gcpsecrets.Delete(t.Context(), s, fixtureSetting())
		if err != nil || deleted != want {
			t.Fatalf("delete %d: deleted %t, error %v", run+1, deleted, err)
		}
	}
	_, deleted := p.Secret("clanker-prod-CLANKER_GCP_BOOTSTRAP")
	_, kept := p.Secret("clanker-prod-CLANKER_ADMIN_EMAIL")
	if deleted || !kept {
		t.Errorf("the deleted secret is there: %t, the other one: %t", deleted, kept)
	}
}
