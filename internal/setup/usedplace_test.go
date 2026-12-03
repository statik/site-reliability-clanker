package setup

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// existingEnvironment gives the environment prod-1 of a surveyed wizard a home stack in the
// network vpc-1 of eu-west-1 with one subnet that the survey would not choose, as a run that
// stopped after phase 1 leaves it: home.tfvars and a state with resources.
func existingEnvironment(t *testing.T, server *Server, handler http.Handler) {
	t.Helper()
	if code, body := post(t, server, handler, "/api/target",
		`{"target":"aws","env":"prod-1"}`); code != http.StatusOK {
		t.Fatalf("target: status = %d, body = %v", code, body)
	}
	home := filepath.Join(server.installer.Root, "prod-1")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteHomeVars(filepath.Join(home, "home.tfvars"), HomeVars{Env: "prod-1",
		Region: "eu-west-1", Network: "vpc-1", Subnets: []string{"subnet-b", "subnet-a"},
		AccessCIDRs: []string{"10.8.0.0/16"}}); err != nil {
		t.Fatal(err)
	}
	state := `{"version":4,"resources":[{"mode":"managed","type":"aws_kms_key",` +
		`"instances":[{"attributes":{}}]}]}`
	if err := os.WriteFile(filepath.Join(home, "home.tfstate"), []byte(state),
		0o600); err != nil {
		t.Fatal(err)
	}
}

// A wizard that starts again for an environment whose home stack exists knows its network
// from home.tfvars, and keeps it with its subnets.
func TestTheWizardKnowsTheNetworkOfAnExistingEnvironment(t *testing.T) {
	server, handler := surveyedServer(t, nil)
	existingEnvironment(t, server, handler)
	_, view := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	used, _ := view["used_place"].(map[string]any)
	if used["network"] != "vpc-1" || used["region"] != "eu-west-1" {
		t.Fatalf("used_place = %v, want vpc-1 in eu-west-1", view["used_place"])
	}
	if code, body := post(t, server, handler, "/api/aws/place",
		`{"mode":"existing","network":"vpc-1","access_cidrs":["10.8.0.0/16"]}`); code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	if !slices.Equal(server.state.Subnets, []string{"subnet-b", "subnet-a"}) {
		t.Errorf("subnets = %v, want those of home.tfvars", server.state.Subnets)
	}
}

// Another network, or a new one, for an environment whose home stack exists would replace the
// core, the database and the load balancer: the wizard refuses it and names Remove.
func TestTheWizardRefusesAnotherNetworkForAnExistingEnvironment(t *testing.T) {
	server, handler := surveyedServer(t, nil)
	existingEnvironment(t, server, handler)
	home := filepath.Join(server.installer.Root, "prod-1")
	if err := WriteHomeVars(filepath.Join(home, "home.tfvars"), HomeVars{Env: "prod-1",
		Region: "eu-west-1", Network: "vpc-9", Subnets: []string{"subnet-x"}}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"mode":"existing","network":"vpc-1"}`, `{"mode":"new"}`} {
		code, answer := post(t, server, handler, "/api/aws/place", body)
		message, _ := answer["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(message, "vpc-9") ||
			!strings.Contains(message, "clanker uninstall --cloud aws --env prod-1") {
			t.Errorf("%s: status = %d, error = %q, want a refusal that names vpc-9 and "+
				"the removal", body, code, message)
		}
	}
	if server.state.Network != "" {
		t.Errorf("the refused choice was recorded: %+v", server.state)
	}
}

// After Remove the state of the home stack holds no resource: the environment can go into
// any network.
func TestARemovedEnvironmentCanChooseAnotherNetwork(t *testing.T) {
	server, handler := surveyedServer(t, nil)
	existingEnvironment(t, server, handler)
	home := filepath.Join(server.installer.Root, "prod-1")
	if err := WriteHomeVars(filepath.Join(home, "home.tfvars"), HomeVars{Env: "prod-1",
		Region: "eu-west-1", Network: "vpc-9", Subnets: []string{"subnet-x"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "home.tfstate"),
		[]byte(`{"version":4,"resources":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, view := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if view["used_place"] != nil {
		t.Errorf("used_place = %v, want none after Remove", view["used_place"])
	}
	if code, body := post(t, server, handler, "/api/aws/place",
		`{"mode":"existing","network":"vpc-1"}`); code != http.StatusOK {
		t.Errorf("status = %d, body = %v", code, body)
	}
}
