package gcptarget

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// bootstrapOutputs are the outputs of layer 00-bootstrap on Google Cloud, as
// platform/stacks/gcp/00-bootstrap/outputs.tf declares them.
var bootstrapOutputs = []string{"backup_bucket", "clanker_ttl", "deny_guard",
	"evidence_bucket", "identities", "node_service_account", "permission_guard",
	"postgres_admin_secret", "project_id", "region", "state_backend"}

// backendSettings are the keys of the output state_backend. The control plane adds the
// prefix of each layer itself.
var backendSettings = []string{"bucket"}

var (
	// projectID is the ID of a Google Cloud project.
	projectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	// regionName is the name of a Google Cloud region, such as us-central1.
	regionName = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	// serviceAccountID is the account ID of a service account: the part of its email before
	// the @.
	serviceAccountID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

// Bootstrap is what the control plane needs from layer 00-bootstrap on Google Cloud. A
// person applies that layer with the installer or `clanker bootstrap --cloud gcp`, so its
// outputs come to the control plane as a setting and not from an apply job.
type Bootstrap struct {
	// Outputs are the values of the outputs by name, as an apply job reports them.
	Outputs map[string]any
	// Accounts gives the email of the agent account of each identity: the output
	// identities.
	Accounts map[string]string
	// Backend is the output state_backend: the settings of the gcs backend of the other
	// layers, without the prefix of a layer.
	Backend map[string]string
	// Project is the project of the environment: the output project_id.
	Project string
	// Region is the region of the environment: the output region.
	Region string
	// DenyGuard reports whether an IAM deny policy covers the agent accounts: the output
	// deny_guard.
	DenyGuard bool
}

// output is one output as `tofu output -json` prints it.
type output struct {
	Sensitive *bool           `json:"sensitive"`
	Type      json.RawMessage `json:"type"`
	Value     json.RawMessage `json:"value"`
}

// strictDecode decodes text into v and refuses a field that v does not have.
func strictDecode(text []byte, v any) error {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	return decoder.Decode(v)
}

// ParseBootstrap reads what `tofu output -json` prints for layer 00-bootstrap on Google
// Cloud. It refuses an output that the layer does not have, an output that is missing, a
// sensitive output, and a value of state_backend, identities, project_id, region or
// deny_guard that is not valid.
func ParseBootstrap(text string) (Bootstrap, error) {
	raw := map[string]output{}
	if err := strictDecode([]byte(text), &raw); err != nil {
		return Bootstrap{}, fmt.Errorf("the outputs of layer 00-bootstrap are not what `tofu "+
			"output -json` prints: %w", err)
	}
	for name := range raw {
		if !slices.Contains(bootstrapOutputs, name) {
			return Bootstrap{}, fmt.Errorf("layer 00-bootstrap has no output %q: the outputs "+
				"are %s", name, strings.Join(bootstrapOutputs, ", "))
		}
	}
	b := Bootstrap{Outputs: map[string]any{}}
	for _, name := range bootstrapOutputs {
		value, err := outputValue(raw, name)
		if err != nil {
			return Bootstrap{}, err
		}
		b.Outputs[name] = value
	}
	if err := b.readValues(raw); err != nil {
		return Bootstrap{}, err
	}
	return b, nil
}

// readValues reads the outputs that the control plane uses into b.
func (b *Bootstrap) readValues(raw map[string]output) error {
	var err error
	if b.Project, err = parseText(raw, "project_id", projectID, "a project ID"); err != nil {
		return err
	}
	if b.Region, err = parseText(raw, "region", regionName,
		"the name of a region such as us-central1"); err != nil {
		return err
	}
	if b.Backend, err = parseBackend(raw["state_backend"].Value); err != nil {
		return err
	}
	if err := json.Unmarshal(raw["deny_guard"].Value, &b.DenyGuard); err != nil {
		return fmt.Errorf("the output deny_guard of layer 00-bootstrap is not true or false: %w",
			err)
	}
	if err := json.Unmarshal(raw["identities"].Value, &b.Accounts); err != nil {
		return fmt.Errorf("the output identities of layer 00-bootstrap is not a map of text "+
			"values: %w", err)
	}
	if err := checkAccounts(b.Accounts, b.Project); err != nil {
		return fmt.Errorf("the output identities of layer 00-bootstrap: %w", err)
	}
	return nil
}

// outputValue returns the value of one output, which must be there and not be sensitive.
func outputValue(raw map[string]output, name string) (any, error) {
	o, found := raw[name]
	if !found {
		return nil, fmt.Errorf("the output %s of layer 00-bootstrap is missing: apply layer "+
			"00-bootstrap of this release, and give every output that `tofu output -json` "+
			"prints for it then", name)
	}
	if o.Sensitive == nil || o.Value == nil {
		return nil, fmt.Errorf("the output %s of layer 00-bootstrap has no `sensitive` or no "+
			"`value`: give it as `tofu output -json` prints it", name)
	}
	if *o.Sensitive {
		return nil, fmt.Errorf("the output %s of layer 00-bootstrap is sensitive: the setting "+
			"holds no secret, and the layer has no sensitive output", name)
	}
	var value any
	if err := json.Unmarshal(o.Value, &value); err != nil {
		return nil, fmt.Errorf("the value of the output %s of layer 00-bootstrap: %w", name, err)
	}
	return value, nil
}

// parseText reads an output whose value is text that pattern matches.
func parseText(raw map[string]output, name string, pattern *regexp.Regexp,
	want string) (string, error) {
	var value string
	if err := json.Unmarshal(raw[name].Value, &value); err != nil {
		return "", fmt.Errorf("the output %s of layer 00-bootstrap is not text: %w", name, err)
	}
	if !pattern.MatchString(value) {
		return "", fmt.Errorf("the output %s of layer 00-bootstrap is %q, which is not %s", name,
			value, want)
	}
	return value, nil
}

// parseBackend reads the output state_backend: exactly the settings in backendSettings,
// each with a value.
func parseBackend(value json.RawMessage) (map[string]string, error) {
	backend := map[string]string{}
	if err := json.Unmarshal(value, &backend); err != nil {
		return nil, fmt.Errorf("the output state_backend of layer 00-bootstrap is not a map of "+
			"text values: %w", err)
	}
	for name := range backend {
		if !slices.Contains(backendSettings, name) {
			return nil, fmt.Errorf("the output state_backend of layer 00-bootstrap has the "+
				"setting %q, which the control plane does not give to a layer: the settings "+
				"are %s", name, strings.Join(backendSettings, ", "))
		}
	}
	for _, name := range backendSettings {
		if backend[name] == "" {
			return nil, fmt.Errorf("the output state_backend of layer 00-bootstrap has no "+
				"value for %s", name)
		}
	}
	return backend, nil
}

// checkAccounts refuses accounts that name no identity or that are not service accounts of
// the project.
func checkAccounts(accounts map[string]string, project string) error {
	if len(accounts) == 0 {
		return errors.New("the accounts of the identities name no identity")
	}
	for identity, email := range accounts {
		id, domain, _ := strings.Cut(email, "@")
		if !serviceAccountID.MatchString(id) || domain != accountDomain(project) {
			return fmt.Errorf("the account of the identity %s is %q, which is not the email of "+
				"a service account of the project %s", identity, email, project)
		}
	}
	return nil
}
