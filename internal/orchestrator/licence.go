package orchestrator

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// The licence of a host pack (docs/PACKS.md E.12). A pack whose inputs are a licence can be
// added before the licence arrives; it then runs and needs a licence. The steps on the host
// print the status of the licence manager of the application between two marks, and the
// core keeps the newest lines of each pack from the log of each apply of 50-app.

const (
	licenceStatusStart = "--- licence status of "
	licenceStatusEnd   = "--- end of the licence status of "
	// localExec ends the prefix that OpenTofu puts before each line of a provisioner.
	localExec = "(local-exec): "
	// maxStatusLines bounds the lines of a status that the core keeps.
	maxStatusLines = 40
)

// Licence is the state of the licence of a host pack.
type Licence struct {
	// Needed is true while no licence that a person gave is on the host: none was given, or
	// the step licence has not brought the one that was given.
	Needed bool `json:"needed"`
	// Given are the keys of the inputs that a person gave, such as license-file, and GivenAt
	// and GivenBy say when and who. Empty when none was given.
	Given   []string `json:"given"`
	GivenAt string   `json:"given_at,omitempty"`
	GivenBy string   `json:"given_by,omitempty"`
	// Status has the lines of the status of the licence manager that the newest step on the
	// host printed, StatusAt when, and StatusWorkItem the work item of that apply.
	Status         []string `json:"status"`
	StatusAt       string   `json:"status_at,omitempty"`
	StatusWorkItem string   `json:"status_work_item,omitempty"`
	// Inputs are the inputs that a person gives, for the form "Give a licence".
	Inputs []LicenceInput `json:"inputs"`
}

// LicenceInput is an input of the licence of a host pack.
type LicenceInput struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
}

// licenceStatus is the newest status of the licence of a pack in the kv table.
type licenceStatus struct {
	Lines    []string `json:"lines"`
	At       string   `json:"at"`
	WorkItem string   `json:"work_item"`
}

func licenceStatusKey(env, name string) string { return "licence-status/" + env + "/" + name }

// licenceFindingPrefix starts the key of each finding that a host pack needs a licence.
func licenceFindingPrefix(env, name string) string {
	return "licence:" + env + ":" + name + ":"
}

// LicenceFindingKey is the key of the finding that a host pack needs a licence, for the
// addition of the pack by the work item added: a pack that is added again gets a new one.
func LicenceFindingKey(env, name, added string) string {
	return licenceFindingPrefix(env, name) + added
}

// TakesLicence reports whether a pack has inputs that are a licence: a host pack with an
// input that a person gives.
func TakesLicence(p pack.Pack) bool {
	return len(LicenceInputs(p)) > 0
}

// LicenceInputs returns the inputs of the licence of a host pack: each input that a person
// gives. A pack that is not a host pack has none.
func LicenceInputs(p pack.Pack) []LicenceInput {
	inputs := []LicenceInput{}
	if !p.IsHost() {
		return inputs
	}
	for _, input := range p.Deploy.Inputs {
		if input.Kind != pack.InputGenerated {
			inputs = append(inputs, LicenceInput{Key: input.Key, Title: input.Title,
				Kind: input.Kind})
		}
	}
	return inputs
}

// HostLicence returns the state of the licence of a host pack of env, or false for a pack
// that takes no licence. It reads only the database, so the monitor and the API call it too.
func HostLicence(db *sql.DB, env string, p pack.Pack) (Licence, bool, error) {
	if !TakesLicence(p) {
		return Licence{}, false, nil
	}
	state := Licence{Given: []string{}, Status: []string{}, Inputs: LicenceInputs(p)}
	var record hostInputs
	if err := readKV(db, hostInputsKey(env, p.Name), &record); err != nil {
		return Licence{}, false, err
	}
	var status licenceStatus
	if err := readKV(db, licenceStatusKey(env, p.Name), &status); err != nil {
		return Licence{}, false, err
	}
	outputs, err := store.LayerOutputs(db, env, AppLayer)
	if err != nil {
		return Licence{}, false, err
	}
	applied, _ := outputs[hostInputsOutput].(map[string]any)
	was, _ := applied[p.Name].(float64)
	state.Needed = record.Revision == 0 || uint32(was) != record.Revision
	if record.Given != nil {
		state.Given, state.GivenAt, state.GivenBy = record.Given, record.At, record.Actor
	}
	if status.Lines != nil {
		state.Status, state.StatusAt, state.StatusWorkItem = status.Lines, status.At,
			status.WorkItem
	}
	return state, true, nil
}

// readKV decodes the JSON of a key of the kv table into value. A key that is not there
// leaves value as it is.
func readKV(db *sql.DB, key string, value any) error {
	text, err := store.GetKV(db, key)
	if err != nil || text == "" {
		return err
	}
	if err := json.Unmarshal([]byte(text), value); err != nil {
		return fmt.Errorf("decode %s: %w", key, err)
	}
	return nil
}

// recordLicenceStatus keeps the newest status of the licence of each host pack that the log
// of an apply job of 50-app prints, also of an apply that failed.
func (o *Orchestrator) recordLicenceStatus(wi WorkItem, job int64) {
	log, err := o.JobLog(job)
	if err == nil {
		for name, lines := range parseLicenceStatus(log) {
			text, _ := json.Marshal(licenceStatus{Lines: lines, At: o.now(), WorkItem: wi.ID})
			if err = store.SetKV(o.DB, licenceStatusKey(wi.Env, name), string(text)); err != nil {
				break
			}
		}
	}
	if err != nil {
		o.emit(audit.Event{Type: "licence.status_failed", Actor: "orchestrator", Env: wi.Env,
			WorkItem: wi.ID, Summary: "The core could not keep the status of the licences " +
				"from the log of job " + fmt.Sprint(job) + ": " + err.Error()})
	}
}

// parseLicenceStatus returns the lines of the last status of the licence of each pack in a
// log. A line can have the prefix of a provisioner of OpenTofu.
func parseLicenceStatus(log string) map[string][]string {
	found := map[string][]string{}
	name, lines := "", []string(nil)
	for _, line := range strings.Split(log, "\n") {
		if _, after, cut := strings.Cut(line, localExec); cut {
			line = after
		}
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, licenceStatusStart):
			name = strings.TrimSpace(strings.TrimPrefix(line, licenceStatusStart))
			lines = []string{}
		case name != "" && line == licenceStatusEnd+name:
			found[name], name = lines, ""
		case name != "" && len(lines) < maxStatusLines:
			lines = append(lines, line)
		}
	}
	return found
}
