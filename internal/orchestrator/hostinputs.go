package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// The inputs of a host pack, such as its licence (docs/PACKS.md E.6 and E.12). They never go
// through OpenTofu or into the cluster: the core writes each value into a parameter of the
// host below /clanker-host/<env>/<name>/inputs/, and keeps in its database only the revision
// of the values, a keyed hash, and the keys of the inputs that a person gave. 50-app gets
// the revisions in TF_VAR_host_inputs_revision, and a new revision runs the step licence of
// the pack on its host.

const (
	// hostInputsVariable is the job variable of 50-app with the revision of the inputs of
	// each host pack.
	hostInputsVariable = "TF_VAR_host_inputs_revision"
	// hostInputsOutput is the output of 50-app with the revisions that its last apply
	// brought to the hosts.
	hostInputsOutput = "host_inputs_revision"
	// MaxHostFile is the size of the largest file input of a host pack, in bytes: a
	// standard parameter of Systems Manager holds 4 KB.
	MaxHostFile = 4096
)

// HostInputStore writes the inputs of a host pack where its host reads them: SecureString
// parameters of Systems Manager on AWS.
type HostInputStore interface {
	// Put writes the value of the parameter name.
	Put(ctx context.Context, name, value string) error
	// Delete removes the parameter name. A parameter that is not there is no error.
	Delete(ctx context.Context, name string) error
}

// InputSecrets makes what the core derives from the signing key of its broker for the inputs
// of a pack (internal/packinputs).
type InputSecrets interface {
	// Generated returns the value of a generated input of a pack.
	Generated(pack, input string) (string, error)
	// Revision returns the keyed hash of the values of the inputs of a pack.
	Revision(values map[string]string) uint32
}

// hostInputs is the record of the inputs of a host pack in the kv table. It holds no value.
type hostInputs struct {
	Revision uint32   `json:"revision"`
	Given    []string `json:"given"`
	At       string   `json:"at"`
	Actor    string   `json:"actor"`
}

func hostInputsKey(env, name string) string { return "host-inputs/" + env + "/" + name }

// HostInputParameter returns the parameter of an input of a host pack.
func HostInputParameter(env, name, key string) string {
	return "/clanker-host/" + env + "/" + name + "/inputs/" + key
}

// GiveResult is the answer of GiveInputs.
type GiveResult struct {
	Pack string `json:"pack"`
	// Given are the keys of the inputs that the person gave.
	Given []string `json:"given"`
	// WorkItem is the work item that brings the inputs to the host, or nil: then Note says
	// when they reach it.
	WorkItem *WorkItem `json:"work_item"`
	Note     string    `json:"note"`
}

// GiveInputs saves inputs that a person gives to an installed host pack after its install,
// such as a licence file or key (docs/PACKS.md E.12), and opens the work item that runs the
// step licence on the host that runs now. values has the text of each input by its key, a
// file in base64 as in its setting CLANKER_PACK_<NAME>_<KEY>. No error and no event holds a
// value.
func (o *Orchestrator) GiveInputs(ctx context.Context, env, name string,
	values map[string]string, actor string) (GiveResult, error) {
	installed, err := o.InstalledPacks(env)
	if err != nil {
		return GiveResult{}, err
	}
	entry, inCatalog := o.Catalog[name]
	if !inCatalog || !slices.ContainsFunc(installed, func(i InstalledPack) bool {
		return i.Name == name
	}) {
		return GiveResult{}, fmt.Errorf("%w: the environment %s has no pack %q", ErrInvalid,
			env, name)
	}
	record, err := o.saveHostInputs(ctx, env, entry.Pack, values, actor)
	if err != nil {
		return GiveResult{}, err
	}
	return o.applyGiven(ctx, env, entry.Pack, record)
}

// settingsActor is the actor of the inputs that the core gives from its settings. No person
// has this name.
const settingsActor = "orchestrator"

// GiveHostSettings gives each installed host pack of env the inputs that the settings of the
// core have for it, such as the licence key of the home stack. The core calls it at its
// start, before ApplyNewInputs. A pack that fails does not stop the others.
func (o *Orchestrator) GiveHostSettings(ctx context.Context, env string) error {
	installed, err := o.InstalledPacks(env)
	if err != nil {
		return err
	}
	var failures []error
	for _, row := range installed {
		if entry, ok := o.Catalog[row.Name]; ok {
			failures = append(failures, o.giveHostSettings(ctx, env, entry.Pack))
		}
	}
	return errors.Join(failures...)
}

// giveHostSettings saves the inputs that the settings of the core have for a host pack. What
// a person gave stays: the settings replace only what came from the settings before, when
// it has another value.
func (o *Orchestrator) giveHostSettings(ctx context.Context, env string, p pack.Pack) error {
	if !p.IsHost() || o.HostSettings == nil || o.HostInputs == nil || o.InputSecrets == nil {
		return nil
	}
	values := o.HostSettings(p)
	if len(values) == 0 {
		return nil
	}
	if keep, err := o.keepsHostInputs(env, p, values); err != nil || keep {
		return err
	}
	_, err := o.saveHostInputs(ctx, env, p, values, settingsActor)
	return err
}

// keepsHostInputs reports whether the pack keeps the inputs that it has: those of a person,
// or those of the settings when values has the same revision.
func (o *Orchestrator) keepsHostInputs(env string, p pack.Pack, values map[string]string) (bool,
	error) {
	record, err := o.hostRecord(env, p.Name)
	if err != nil || record.Revision == 0 || record.Actor != settingsActor {
		return record.Revision != 0, err
	}
	given, err := givenHostValues(p, values)
	if err != nil {
		return false, err
	}
	for _, input := range p.Deploy.Inputs {
		if input.Kind != pack.InputGenerated {
			continue
		}
		if given[input.Key], err = o.InputSecrets.Generated(p.Name, input.Key); err != nil {
			return false, err
		}
	}
	return o.InputSecrets.Revision(given) == record.Revision, nil
}

// givenHostValues returns the value of each input from its text, as packinputs.Given does.
func givenHostValues(p pack.Pack, values map[string]string) (map[string]string, error) {
	given, err := packinputs.Given(p, func(setting string) string {
		for _, input := range p.Deploy.Inputs {
			if input.Setting(p.Name) == setting {
				return values[input.Key]
			}
		}
		return ""
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return given, nil
}

// saveHostInputs checks the inputs that a person gives to a host pack, writes each value
// and each generated input into the parameters of its host, removes the parameter of each
// other input of the same groups, and records the new revision.
func (o *Orchestrator) saveHostInputs(ctx context.Context, env string, p pack.Pack,
	values map[string]string, actor string) (hostInputs, error) {
	if err := o.checkGiven(p, values); err != nil {
		return hostInputs{}, err
	}
	given, err := givenHostValues(p, values)
	if err != nil {
		return hostInputs{}, err
	}
	if err := checkHostValues(p, given); err != nil {
		return hostInputs{}, err
	}
	record, err := o.writeHostInputs(ctx, env, p, given, actor)
	if err != nil {
		return hostInputs{}, err
	}
	o.emit(audit.Event{Type: "pack.inputs_given", Actor: actor, Env: env,
		Summary: fmt.Sprintf("%s gave %s to %s", actor, strings.Join(record.Given, " and "),
			p.Title),
		Data: map[string]any{"pack": p.Name, "inputs": record.Given}})
	return record, nil
}

// checkGiven checks that the core can give inputs to the pack, and that each key is an
// input that a person gives.
func (o *Orchestrator) checkGiven(p pack.Pack, values map[string]string) error {
	if !p.IsHost() || o.HostInputs == nil || o.InputSecrets == nil {
		return fmt.Errorf("%w: the core takes inputs this way only for a host pack on AWS; "+
			"for %s set the settings CLANKER_PACK_%s_* and start the core again "+
			"(docs/PACKS.md D.4)", ErrInvalid, p.Title,
			strings.ToUpper(strings.ReplaceAll(p.Name, "-", "_")))
	}
	if len(values) == 0 {
		return fmt.Errorf("%w: give at least one input of %s", ErrInvalid, p.Title)
	}
	for key := range values {
		if !slices.ContainsFunc(p.Deploy.Inputs, func(input pack.Input) bool {
			return input.Key == key && input.Kind != pack.InputGenerated
		}) {
			return fmt.Errorf("%w: %s has no input %q that a person gives", ErrInvalid,
				p.Title, key)
		}
	}
	return nil
}

// checkHostValues refuses a file that a parameter of a host cannot hold.
func checkHostValues(p pack.Pack, given map[string]string) error {
	for _, input := range p.Deploy.Inputs {
		if input.Kind == pack.InputFile && len(given[input.Key]) > MaxHostFile {
			return fmt.Errorf("%w: the %s has %d bytes; a host takes at most %d",
				ErrInvalid, strings.ToLower(input.Title), len(given[input.Key]), MaxHostFile)
		}
	}
	return nil
}

// writeHostInputs writes the values and the generated inputs of a host pack into the
// parameters of its host, removes the parameters of the other inputs of the groups of the
// values, and records the revision. The licence that a person gives replaces the one before:
// a key after a file removes the file.
func (o *Orchestrator) writeHostInputs(ctx context.Context, env string, p pack.Pack,
	given map[string]string, actor string) (hostInputs, error) {
	values := maps.Clone(given)
	groups := []string{}
	for _, input := range p.Deploy.Inputs {
		if _, ok := given[input.Key]; ok && input.Group != "" {
			groups = append(groups, input.Group)
		}
	}
	for _, input := range p.Deploy.Inputs {
		parameter := HostInputParameter(env, p.Name, input.Key)
		var err error
		switch {
		case input.Kind == pack.InputGenerated:
			if values[input.Key], err = o.InputSecrets.Generated(p.Name, input.Key); err == nil {
				err = o.HostInputs.Put(ctx, parameter, values[input.Key])
			}
		case given[input.Key] != "":
			err = o.HostInputs.Put(ctx, parameter, given[input.Key])
		case slices.Contains(groups, input.Group):
			err = o.HostInputs.Delete(ctx, parameter)
		}
		if err != nil {
			return hostInputs{}, fmt.Errorf("the input %s of %s: %w", input.Key, p.Title, err)
		}
	}
	record := hostInputs{Revision: o.InputSecrets.Revision(values),
		Given: slices.Sorted(maps.Keys(given)), At: o.now(), Actor: actor}
	text, err := json.Marshal(record)
	if err != nil {
		return hostInputs{}, fmt.Errorf("encode the inputs of %s: %w", p.Name, err)
	}
	return record, store.SetKV(o.DB, hostInputsKey(env, p.Name), string(text))
}

// applyGiven opens and plans the work item that brings the new inputs of a host pack to its
// host, and links the finding that the pack needs a licence to it. When it cannot open one,
// the note says when the inputs reach the host.
func (o *Orchestrator) applyGiven(ctx context.Context, env string, p pack.Pack,
	record hostInputs) (GiveResult, error) {
	result := GiveResult{Pack: p.Name, Given: record.Given}
	wi, found, err := o.applyNewInputs(env, RequestedViaOf(ctx))
	if err != nil {
		return result, err
	}
	if !found {
		other, layer, busy, err := o.openWork(env, []string{AppLayer})
		switch {
		case err != nil:
			return result, err
		case busy:
			result.Note = fmt.Sprintf("The inputs are saved. %s is open and changes %s; "+
				"when it ends, the core opens the work item that brings them to the host.",
				other.ID, layer)
		default:
			result.Note = fmt.Sprintf("The inputs are saved. The next apply of %s brings "+
				"them to the host.", AppLayer)
		}
		return result, nil
	}
	if _, err := o.DB.Exec(`UPDATE findings SET work_item = $1 WHERE env = $2 AND key LIKE $3
		AND state = 'open'`, wi.ID, env, licenceFindingPrefix(env, p.Name)+"%"); err != nil {
		return result, fmt.Errorf("link the finding of the licence of %s: %w", p.Name, err)
	}
	o.planInBackground(ctx, wi)
	result.WorkItem = &wi
	result.Note = "The inputs are saved. " + wi.ID + " brings them to the host after its approval."
	return result, nil
}

// planInBackground plans a new work item, and records a failure of the plan.
func (o *Orchestrator) planInBackground(ctx context.Context, wi WorkItem) {
	o.applies.Add(1)
	go func() {
		defer o.applies.Done()
		if _, err := o.PlanWorkItem(context.WithoutCancel(ctx), wi.ID); err != nil {
			o.emit(audit.Event{Type: "plan.failed", Actor: "orchestrator", Env: wi.Env,
				WorkItem: wi.ID, Summary: "Plan of " + wi.Title + " failed: " + err.Error()})
		}
	}()
}

// hostRecord returns the record of the inputs of a host pack, empty when none was given.
func (o *Orchestrator) hostRecord(env, name string) (hostInputs, error) {
	var record hostInputs
	err := readKV(o.DB, hostInputsKey(env, name), &record)
	return record, err
}

// hostRevisions returns the revision of the inputs of each host pack of the catalog that has
// inputs in env, also of a pack that a work item adds now. The layer reads the revision of
// a pack that it has.
func (o *Orchestrator) hostRevisions(env string) (map[string]uint32, error) {
	revisions := map[string]uint32{}
	for _, name := range slices.Sorted(maps.Keys(o.Catalog)) {
		if !o.Catalog[name].Pack.IsHost() {
			continue
		}
		record, err := o.hostRecord(env, name)
		if err != nil {
			return nil, err
		}
		if record.Revision > 0 {
			revisions[name] = record.Revision
		}
	}
	return revisions, nil
}

// changedHostInputs returns the installed host packs of env whose inputs have another
// revision than the last apply of 50-app brought to their hosts. A layer from before the
// output of the revisions has none: its next apply brings them.
func (o *Orchestrator) changedHostInputs(env string) ([]pack.Pack, error) {
	outputs, err := store.LayerOutputs(o.DB, env, AppLayer)
	if err != nil {
		return nil, err
	}
	applied, hasOutput := outputs[hostInputsOutput].(map[string]any)
	if !hasOutput {
		return nil, nil
	}
	revisions, err := o.hostRevisions(env)
	if err != nil {
		return nil, err
	}
	installed, err := o.InstalledPacks(env)
	if err != nil {
		return nil, err
	}
	changed := []pack.Pack{}
	for _, row := range installed {
		revision := revisions[row.Name]
		if was, _ := applied[row.Name].(float64); revision != 0 && uint32(was) != revision {
			changed = append(changed, o.Catalog[row.Name].Pack)
		}
	}
	return changed, nil
}

// forgetHostInputs removes the parameters and the record of the inputs of a host pack that
// left the environment, so that a trial licence never reaches a second machine when the pack
// is added again (docs/PACKS.md E.12, rule 2). A failure is an event, not an error: the
// removal of the pack is done.
func (o *Orchestrator) forgetHostInputs(ctx context.Context, env string, p pack.Pack) {
	if !p.IsHost() || len(p.Deploy.Inputs) == 0 {
		return
	}
	var failures []error
	if o.HostInputs != nil {
		for _, input := range p.Deploy.Inputs {
			if err := o.HostInputs.Delete(ctx, HostInputParameter(env, p.Name,
				input.Key)); err != nil {
				failures = append(failures, err)
			}
		}
	}
	if _, err := o.DB.Exec(`DELETE FROM kv WHERE key = $1`,
		hostInputsKey(env, p.Name)); err != nil {
		failures = append(failures, err)
	}
	if err := errors.Join(failures...); err != nil {
		o.emit(audit.Event{Type: "pack.inputs_left", Actor: "orchestrator", Env: env,
			Summary: fmt.Sprintf("The inputs of the removed pack %s could not all be removed "+
				"from /clanker-host/%s/%s/inputs/: %v", p.Title, env, p.Name, err),
			Data: map[string]any{"pack": p.Name}})
	}
}
