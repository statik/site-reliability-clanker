package setup

import (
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
