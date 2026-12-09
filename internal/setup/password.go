package setup

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"slices"
)

// keycloakUsers are the users of Keycloak that the home stack creates. The output
// <user>_password of the stack holds the password of each.
var keycloakUsers = []string{"admin", "approver"}

// Password returns the password of a user of Keycloak of an environment on AWS: admin or
// approver. It reads the state file of the home stack on this machine, so it needs no
// AWS sign-in and no OpenTofu. No error holds the password.
func (i *Installer) Password(env, user string) (string, error) {
	if !slices.Contains(keycloakUsers, user) {
		return "", invalid("the user %q does not exist: give admin or approver", user)
	}
	home, err := i.home(env)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(home.dir); errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("this machine has no installation of the environment %s on "+
			"AWS: %s does not exist", env, home.dir)
	}
	password, found, err := statePassword(home.state(), user)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("the state of the home stack of %s has no password of the %s "+
			"yet: the installation makes it when it applies phase 1", env, user)
	}
	return password, nil
}

// statePassword reads the output <user>_password from a state file of OpenTofu. No file
// is a home stack that was never applied. The errors never quote the file, which holds
// other secrets too.
func statePassword(path, user string) (string, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the state of the home stack: %w", err)
	}
	var state struct {
		Outputs map[string]struct {
			Value json.RawMessage `json:"value"`
		} `json:"outputs"`
	}
	if json.Unmarshal(data, &state) != nil {
		return "", false, fmt.Errorf("%s is not a state file that OpenTofu wrote. When an "+
			"installation runs, try again after it", path)
	}
	output, found := state.Outputs[user+"_password"]
	if !found {
		return "", false, nil
	}
	var password string
	if json.Unmarshal(output.Value, &password) != nil || password == "" {
		return "", false, fmt.Errorf("the output %s_password in %s is not a password", user,
			path)
	}
	return password, true, nil
}

// SigningKey returns the signing key of the broker of an environment on AWS, from the
// parameter CLANKER_SIGNING_KEY that the home stack writes. The core makes the generated
// inputs of the packs from it (internal/packinputs), so `clanker password --pack` makes the
// same values on this machine. It reads the state file of the home stack, so it needs no
// AWS sign-in. No error holds the key.
func (i *Installer) SigningKey(env string) ([]byte, error) {
	home, err := i.home(env)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(home.state())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("this machine has no state of the home stack of the "+
			"environment %s on AWS: %s does not exist", env, home.state())
	}
	if err != nil {
		return nil, fmt.Errorf("read the state of the home stack: %w", err)
	}
	encoded, found, err := stateParameter(data, signingKeySetting)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", home.state(), err)
	}
	if !found {
		return nil, fmt.Errorf("the state of the home stack of %s has no parameter %s yet: "+
			"the installation makes it when it applies phase 1", env, signingKeySetting)
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("the parameter %s in the state of the home stack of %s is not "+
			"an Ed25519 key in base64", signingKeySetting, env)
	}
	return key, nil
}

// signingKeySetting is the setting of the core that holds the signing key of the broker.
const signingKeySetting = "CLANKER_SIGNING_KEY"

// stateResource is a resource of a state file of OpenTofu, with the value attribute of its
// instances.
type stateResource struct {
	Mode      string `json:"mode"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Instances []struct {
		IndexKey   any `json:"index_key"`
		Attributes struct {
			Value string `json:"value"`
		} `json:"attributes"`
	} `json:"instances"`
}

// stateParameter returns the value of a setting of the core, the parameter of the resource
// aws_ssm_parameter.core with that key, from a state file of the home stack. The errors
// never quote the file.
func stateParameter(data []byte, setting string) (string, bool, error) {
	var state struct {
		Resources []stateResource `json:"resources"`
	}
	if json.Unmarshal(data, &state) != nil {
		return "", false, errors.New("it is not a state file that OpenTofu wrote. When an " +
			"installation runs, try again after it")
	}
	for _, resource := range state.Resources {
		if resource.Mode == "managed" && resource.Type == "aws_ssm_parameter" &&
			resource.Name == "core" {
			value, found := resource.value(setting)
			return value, found, nil
		}
	}
	return "", false, nil
}

// value returns the value attribute of the instance of the resource with the key.
func (r stateResource) value(key string) (string, bool) {
	for _, instance := range r.Instances {
		if instance.IndexKey == key && instance.Attributes.Value != "" {
			return instance.Attributes.Value, true
		}
	}
	return "", false
}

// postPassword answers the password of one user of Keycloak of the environment on AWS.
// The Done page asks for it. It needs no sign-in and no job, so it works after a new start
// of the wizard. The password goes into this answer only: never into the state, a job line
// or an error.
func (s *Server) postPassword(r *http.Request) (any, error) {
	var body struct {
		User string `json:"user"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	if state.Target != TargetAWS || state.Env == "" {
		return nil, invalid("the wizard shows the passwords of an environment on AWS only")
	}
	password, err := s.installer.Password(state.Env, body.User)
	if err != nil {
		return nil, err
	}
	return map[string]string{"password": password}, nil
}

// passwordCommand is the command that prints the password of a user of an environment.
// On macOS it puts the password on the clipboard.
func passwordCommand(env, user string) string {
	command := fmt.Sprintf("clanker password --env %s --user %s", env, user)
	if runtime.GOOS == "darwin" {
		command += " | pbcopy"
	}
	return command
}
