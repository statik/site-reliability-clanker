package main

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
)

// The job variables that carry the inputs of the packs to the layer of the platform, which
// writes them into the Secret <name>-inputs (platform/modules/shared/platform/pack/inputs.tf).
// The first is ephemeral in the layer, so no plan file and no state holds it.
const (
	packInputsVariable         = "TF_VAR_pack_inputs"
	packInputsRevisionVariable = "TF_VAR_pack_inputs_revision"
)

// addPackInputs reads the inputs of the installed packs, and of the other packs of the
// catalog that can be added, from the settings of the core and gives them to the jobs of the
// layers. With no pack that has inputs, the jobs get no variable. An installed pack that
// misses a value stops the start of the core: the application would not run without it.
// Another pack that misses one is left out, and the orchestrator refuses to add it.
//
// A host pack is left out: its inputs never go through OpenTofu or into the cluster. The
// core writes them into the parameters of its host, and 50-app gets only their revision
// (docs/PACKS.md E.6 and E.12).
func addPackInputs(orch *orchestrator.Orchestrator, installed, others []pack.Pack, key []byte,
	getenv func(string) string) error {
	all, revisions := map[string]map[string]string{}, map[string]uint32{}
	for _, app := range append(slices.Clone(installed), others...) {
		if app.IsHost() {
			continue
		}
		values, err := packinputs.Values(app, key, getenv)
		if err != nil && slices.ContainsFunc(installed, func(p pack.Pack) bool {
			return p.Name == app.Name
		}) {
			return err
		}
		if err == nil && len(values) > 0 {
			all[app.Name], revisions[app.Name] = values, packinputs.Revision(key, values)
		}
	}
	orch.InputRevisions = revisions
	orch.PackInputs = func(app pack.Pack) error {
		_, err := packinputs.Given(app, getenv)
		return err
	}
	if len(all) == 0 {
		return nil
	}
	inputs, err := json.Marshal(all)
	if err != nil {
		return fmt.Errorf("encode the inputs of the packs: %w", err)
	}
	revision, err := json.Marshal(revisions)
	if err != nil {
		return fmt.Errorf("encode the revision of the inputs of the packs: %w", err)
	}
	if orch.JobVariables == nil {
		orch.JobVariables = map[string]string{}
	}
	orch.JobVariables[packInputsVariable] = string(inputs)
	orch.JobVariables[packInputsRevisionVariable] = string(revision)
	return nil
}
