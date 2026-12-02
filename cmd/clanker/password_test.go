package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// homeWithState makes an empty home with the state of the home stack of test-env in
// ~/.clanker/aws, and returns it. The test never reads the home of the person.
func homeWithState(t *testing.T, state string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".clanker", "aws", "test-env")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "home.tfstate"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

const cliState = `{"version":4,"outputs":{
  "admin_password":{"value":"fake-cli-admin-1","type":"string","sensitive":true},
  "approver_password":{"value":"fake-cli-approver-2","type":"string","sensitive":true}},
  "resources":[]}`

func TestPasswordPrintsThePasswordAlone(t *testing.T) {
	homeWithState(t, cliState)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--env", "test-env", "--user", "admin"}, "fake-cli-admin-1"},
		{[]string{"--env", "test-env", "--user", "approver"}, "fake-cli-approver-2"},
		{[]string{"--env", "test-env"}, "fake-cli-admin-1"},
		{[]string{"--cloud", "aws", "--env", "test-env", "--user", "approver"},
			"fake-cli-approver-2"},
	} {
		var out bytes.Buffer
		if err := runPassword(c.args, &out); err != nil || out.String() != c.want {
			t.Errorf("%v: printed %q, %v; want %q alone", c.args, out.String(), err, c.want)
		}
	}
}

func TestPasswordSaysWhatIsMissingAndPrintsNothing(t *testing.T) {
	homeWithState(t, cliState)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--env", "other-env"}, "this machine has no installation of the " +
			"environment other-env on AWS"},
		{[]string{"--env", "test-env", "--user", "root"}, `the user "root" does not exist`},
		{[]string{"--user", "admin"}, "name the environment: --env NAME"},
		{[]string{"--cloud", "local", "--env", "test-env"}, "give --cloud aws"},
	} {
		var out bytes.Buffer
		err := runPassword(c.args, &out)
		if err == nil || !strings.Contains(err.Error(), c.want) || out.Len() != 0 {
			t.Errorf("%v: printed %q, error %v; want nothing and %q", c.args, out.String(),
				err, c.want)
		}
	}
}

func TestPasswordSaysWhenTheHomeStackHasNoPasswordYet(t *testing.T) {
	homeWithState(t, `{"version":4,"outputs":{},"resources":[]}`)
	var out bytes.Buffer
	err := runPassword([]string{"--env", "test-env", "--user", "approver"}, &out)
	if err == nil || !strings.Contains(err.Error(), "has no password of the approver yet") ||
		out.Len() != 0 {
		t.Errorf("printed %q, error %v", out.String(), err)
	}
}
