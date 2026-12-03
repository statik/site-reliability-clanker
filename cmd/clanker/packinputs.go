package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// The job variables that carry the inputs of the packs to the layer of the platform, which
// writes them into the Secret <name>-inputs (platform/modules/shared/platform/pack/inputs.tf).
// The first is ephemeral in the layer, so no plan file and no state holds it.
const (
	packInputsVariable         = "TF_VAR_pack_inputs"
	packInputsRevisionVariable = "TF_VAR_pack_inputs_revision"
)

// The largest value of an input, in bytes, after the base64 of a file is decoded.
const (
	maxTextInput = 4 << 10
	maxFileInput = 64 << 10
)

// addPackInputs reads the inputs of the installed packs, and of the other packs of the
// catalog that can be added, from the settings of the core and gives them to the jobs of the
// layers. With no pack that has inputs, the jobs get no variable. An installed pack that
// misses a value stops the start of the core: the application would not run without it.
// Another pack that misses one is left out, and the orchestrator refuses to add it.
func addPackInputs(orch *orchestrator.Orchestrator, installed, others []pack.Pack, key []byte,
	getenv func(string) string) error {
	all, revisions := map[string]map[string]string{}, map[string]uint32{}
	for _, app := range append(slices.Clone(installed), others...) {
		values, err := packInputs(app, getenv)
		if err != nil && slices.ContainsFunc(installed, func(p pack.Pack) bool {
			return p.Name == app.Name
		}) {
			return err
		}
		if err == nil && len(values) > 0 {
			all[app.Name], revisions[app.Name] = values, inputsRevision(key, values)
		}
	}
	orch.PackInputs = func(app pack.Pack) error {
		_, err := packInputs(app, getenv)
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

// packInputs returns the value of each input of the pack that has a setting, by key. The
// setting of a file holds it in base64; the value is the text of the file. It gives the
// scrubber each value, the base64 form and each line of a file that is long enough. It
// returns an error that names the settings when a value is not valid or a need has none.
// No error holds a value.
func packInputs(app pack.Pack, getenv func(string) string) (map[string]string, error) {
	values := map[string]string{}
	for _, input := range app.Deploy.Inputs {
		setting := input.Setting(app.Name)
		raw := strings.TrimSpace(getenv(setting))
		if raw == "" {
			continue
		}
		value, err := inputValue(input, raw)
		if err != nil {
			return nil, fmt.Errorf("the setting %s for the input %s of the pack %s: %w",
				setting, input.Key, app.Name, err)
		}
		registerInput(raw, value)
		values[input.Key] = value
	}
	return values, missingInputs(app, values)
}

// inputValue returns the value of an input from the text of its setting.
func inputValue(input pack.Input, raw string) (string, error) {
	if input.Kind == pack.InputText {
		if len(raw) > maxTextInput || strings.ContainsAny(raw, "\r\n") {
			return "", fmt.Errorf("it must be one line of %d bytes or less", maxTextInput)
		}
		return raw, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", errors.New("it is not base64: give the file in standard base64 on one " +
			"line, for example the output of base64 < FILE | tr -d '\\n'")
	}
	if len(decoded) > maxFileInput {
		return "", fmt.Errorf("the file has %d bytes; the limit is %d", len(decoded),
			maxFileInput)
	}
	if !utf8.Valid(decoded) {
		return "", errors.New("the file is not text in UTF-8")
	}
	return string(decoded), nil
}

// registerInput gives the scrubber an input in each form that a text can show: the setting,
// the value, and each line of a file with MinKnownLength bytes or more. A log that prints
// one line of a file then loses that line too.
func registerInput(raw, value string) {
	scrub.Add(raw, value)
	for line := range strings.Lines(value) {
		if line = strings.TrimSpace(line); len(line) >= scrub.MinKnownLength {
			scrub.Add(line)
		}
	}
}

// missingInputs returns an error that names each need of the pack with no value, with the
// settings that can give it and where a setting goes.
func missingInputs(app pack.Pack, values map[string]string) error {
	missing := []string{}
	for _, need := range app.Deploy.InputNeeds() {
		if slices.ContainsFunc(need, func(input pack.Input) bool {
			return values[input.Key] != ""
		}) {
			continue
		}
		alternatives := []string{}
		for _, input := range need {
			alternative := fmt.Sprintf("%s (%s)", input.Setting(app.Name), input.Title)
			if input.Kind == pack.InputFile {
				alternative = fmt.Sprintf("%s (%s, the file in base64)",
					input.Setting(app.Name), input.Title)
			}
			alternatives = append(alternatives, alternative)
		}
		missing = append(missing, strings.Join(alternatives, " or "))
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("the pack %s (%s) does not install without its inputs. Set %s. On the "+
		"local target put each setting in secrets.env of the data directory; on AWS make it "+
		"a SecureString parameter below the parameter path of the control plane",
		app.Name, app.Title, strings.Join(missing, "; and "))
}

// inputsRevision returns a number that changes when a value changes, from 1 to 2^31. The
// layer writes the Secret again when the number changes. The number is in the plan and in
// the state, so it is a keyed hash: it tells nothing about a value to a reader who does
// not hold the key.
func inputsRevision(key []byte, values map[string]string) uint32 {
	mac := hmac.New(sha256.New, key)
	for _, name := range slices.Sorted(maps.Keys(values)) {
		mac.Write([]byte(name + "\x00" + values[name] + "\x00"))
	}
	return binary.BigEndian.Uint32(mac.Sum(nil))>>1 + 1
}
