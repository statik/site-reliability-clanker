// Package packinputs resolves the inputs of a pack (deploy.inputs of the manifest): the
// values that a person gives in the settings CLANKER_PACK_<NAME>_<KEY>, such as a licence,
// and the values that the core makes, such as the password of a first administrator. It
// gives each value to the scrubber. No error holds a value.
package packinputs

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// The largest value of an input, in bytes, after the base64 of a file is decoded.
const (
	MaxTextInput = 4 << 10
	MaxFileInput = 64 << 10
)

// generatedBytes is the length of a generated value before its base64 form: 32 characters.
const generatedBytes = 24

// Values returns the value of each input of the pack by key: the inputs that a person gave
// (Given) and a value for each generated input (Generated). key is the signing key of the
// broker of the environment.
func Values(app pack.Pack, key []byte, getenv func(string) string) (map[string]string, error) {
	values, err := Given(app, getenv)
	if err != nil {
		return nil, err
	}
	for _, input := range app.Deploy.Inputs {
		if input.Kind != pack.InputGenerated {
			continue
		}
		value, err := Generated(key, app.Name, input.Key)
		if err != nil {
			return nil, err
		}
		values[input.Key] = value
	}
	return values, nil
}

// Given returns the value of each input of the pack that has a setting, by key. The setting
// of a file holds it in base64; the value is the text of the file. It gives the scrubber each
// value, the base64 form and each line of a file that is long enough. It returns an error
// that names the settings when a value is not valid or a need has none.
func Given(app pack.Pack, getenv func(string) string) (map[string]string, error) {
	values := map[string]string{}
	for _, input := range app.Deploy.Inputs {
		if input.Kind == pack.InputGenerated {
			continue
		}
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
		register(raw, value)
		values[input.Key] = value
	}
	return values, missing(app, values)
}

// Generated returns the value that the core makes for the generated input of a pack: 32
// characters of base64 for URLs, from HKDF-SHA256 of the signing key of the broker with the
// name of the pack and the key of the input. The core stores no copy: it makes the same
// value again from the signing key, which is a secret of the environment (broker.key of the
// data directory on the local target, a SecureString parameter on AWS). The scrubber gets
// the value.
func Generated(key []byte, name, input string) (string, error) {
	if len(key) == 0 {
		return "", errors.New("the signing key of the broker is empty: the core cannot make " +
			"the generated inputs of the packs")
	}
	info := "clanker pack input " + name + "/" + input
	raw, err := hkdf.Key(sha256.New, key, nil, info, generatedBytes)
	if err != nil {
		return "", fmt.Errorf("make the input %s of the pack %s: %w", input, name, err)
	}
	value := base64.RawURLEncoding.EncodeToString(raw)
	scrub.Add(value)
	return value, nil
}

// inputValue returns the value of an input from the text of its setting.
func inputValue(input pack.Input, raw string) (string, error) {
	if input.Kind == pack.InputText {
		if len(raw) > MaxTextInput || strings.ContainsAny(raw, "\r\n") {
			return "", fmt.Errorf("it must be one line of %d bytes or less", MaxTextInput)
		}
		return raw, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", errors.New("it is not base64: give the file in standard base64 on one " +
			"line, for example the output of base64 < FILE | tr -d '\\n'")
	}
	if len(decoded) > MaxFileInput {
		return "", fmt.Errorf("the file has %d bytes; the limit is %d", len(decoded),
			MaxFileInput)
	}
	if !utf8.Valid(decoded) {
		return "", errors.New("the file is not text in UTF-8")
	}
	return string(decoded), nil
}

// register gives the scrubber an input in each form that a text can show: the setting, the
// value, and each line of a file with MinKnownLength bytes or more. A log that prints one
// line of a file then loses that line too.
func register(raw, value string) {
	scrub.Add(raw, value)
	for line := range strings.Lines(value) {
		if line = strings.TrimSpace(line); len(line) >= scrub.MinKnownLength {
			scrub.Add(line)
		}
	}
}

// missing returns an error that names each need of the pack with no value, with the
// settings that can give it and where a setting goes.
func missing(app pack.Pack, values map[string]string) error {
	needs := []string{}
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
		needs = append(needs, strings.Join(alternatives, " or "))
	}
	if len(needs) == 0 {
		return nil
	}
	return fmt.Errorf("the pack %s (%s) does not install without its inputs. Set %s. On the "+
		"local target put each setting in secrets.env of the data directory, a file that is "+
		"not encrypted and that only its owner can read (mode 0600), as the other secrets of "+
		"the core there; on AWS make it a SecureString parameter below the parameter path of "+
		"the control plane", app.Name, app.Title, strings.Join(needs, "; and "))
}

// Revision returns a number that changes when a value changes, from 1 to 2^31. The layer
// writes the Secret again when the number changes. The number is in the plan and in the
// state, so it is a keyed hash: it tells nothing about a value to a reader who does not
// hold the key.
func Revision(key []byte, values map[string]string) uint32 {
	mac := hmac.New(sha256.New, key)
	for _, name := range slices.Sorted(maps.Keys(values)) {
		mac.Write([]byte(name + "\x00" + values[name] + "\x00"))
	}
	return binary.BigEndian.Uint32(mac.Sum(nil))>>1 + 1
}
