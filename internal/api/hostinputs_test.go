package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
)

// memoryHosts keeps the parameters of the hosts in memory.
type memoryHosts map[string]string

func (m memoryHosts) Put(_ context.Context, name, value string) error {
	m[name] = value
	return nil
}

func (m memoryHosts) Delete(_ context.Context, name string) error {
	delete(m, name)
	return nil
}

// fixedSecrets makes the generated inputs and the revisions with a fixed key.
type fixedSecrets struct{}

func (fixedSecrets) Generated(name, input string) (string, error) {
	return packinputs.Generated([]byte("api-test-key"), name, input)
}

func (fixedSecrets) Revision(values map[string]string) uint32 {
	return packinputs.Revision([]byte("api-test-key"), values)
}

// An approver gives a licence to an installed host pack through the API, as the dashboard
// and an agent do. The Overview shows that the pack still needs it until 50-app brings it
// to the host. No answer and no event holds the key.
func TestAnApproverGivesALicenceToAHostPack(t *testing.T) {
	handler, orch := withPacks(t)
	if err := orch.AddInstalledPack(orchestrator.InstalledPack{Env: "local",
		Name: "connect-vm"}); err != nil {
		t.Fatal(err)
	}
	hosts := memoryHosts{}
	orch.HostInputs, orch.InputSecrets = hosts, fixedSecrets{}
	path := "/api/v1/environments/local/packs/connect-vm/inputs"
	const key = "TEST-KEY-0042-ABCD"
	body := `{"values": {"license-key": "` + key + `"}}`
	if answer := send(handler, http.MethodPost, path, "dave", body); answer.Code != 403 {
		t.Errorf("a viewer: %d %s", answer.Code, answer.Body)
	}
	answer := send(handler, http.MethodPost, path, "alice", body)
	if answer.Code != 200 || strings.Contains(answer.Body.String(), key) ||
		!strings.Contains(answer.Body.String(), `"given":["license-key"]`) {
		t.Fatalf("answer %d %s", answer.Code, answer.Body)
	}
	if hosts["/clanker-host/local/connect-vm/inputs/license-key"] != key {
		t.Errorf("parameters = %v", hosts)
	}
	checkLicenceOfOverview(t, handler)
	for _, event := range eventsOf(t, orch, "pack.inputs_given") {
		if text, _ := json.Marshal(event); strings.Contains(string(text), key) {
			t.Errorf("the event holds the key: %s", text)
		}
	}
	if bad := send(handler, http.MethodPost, path, "alice",
		`{"values": {"admin-password": "mine"}}`); bad.Code != 400 {
		t.Errorf("a generated input: %d %s", bad.Code, bad.Body)
	}
}

// checkLicenceOfOverview checks the installed packs: connect-vm needs its licence, which
// alice gave, and the example pack takes none.
func checkLicenceOfOverview(t *testing.T, handler http.Handler) {
	t.Helper()
	overview := send(handler, http.MethodGet, "/api/v1/environments/local/packs", "dave", "")
	var entries []installedEntry
	if err := json.NewDecoder(overview.Body).Decode(&entries); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		switch {
		case entry.Name == "paperboat" && entry.Licence != nil:
			t.Errorf("a pack without a licence has the state of one: %+v", entry.Licence)
		case entry.Name == "connect-vm" && (entry.Licence == nil || !entry.Licence.Needed ||
			len(entry.Licence.Inputs) != 2 || entry.Licence.GivenBy != "alice"):
			t.Errorf("the licence of connect-vm: %+v", entry.Licence)
		}
	}
}
