package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/packinputs"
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

// testSigningKey is a signing key of the broker for the tests: 64 bytes.
var testSigningKey = bytes.Repeat([]byte{7}, 64)

// dataWithKey makes a data directory with the signing key of the broker in it.
func dataWithKey(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broker.key"), testSigningKey, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The password of the first administrator of Connect is the value that the core makes from
// the signing key, on the local target from broker.key and on AWS from the state of the
// home stack.
func TestPasswordPrintsTheGeneratedInputOfAPack(t *testing.T) {
	want, err := packinputs.Generated(testSigningKey, "connect", "admin-password")
	if err != nil {
		t.Fatal(err)
	}
	homeWithState(t, `{"version":4,"outputs":{},"resources":[{"mode":"managed",
	  "type":"aws_ssm_parameter","name":"core","instances":[{"index_key":"CLANKER_SIGNING_KEY",
	  "attributes":{"value":"`+base64.StdEncoding.EncodeToString(testSigningKey)+`"}}]}]}`)
	data := dataWithKey(t)
	for _, args := range [][]string{
		{"--pack", "connect", "--data", data, "--source", "../.."},
		{"--pack", "connect", "--input", "admin-password", "--cloud", "local", "--data", data,
			"--source", "../.."},
		{"--pack", "connect", "--cloud", "aws", "--env", "test-env", "--source", "../.."},
	} {
		var out bytes.Buffer
		if err := runPassword(args, &out); err != nil || out.String() != want {
			t.Errorf("%v: printed %q, %v; want the generated value alone", args, out.String(),
				err)
		}
	}
}

func TestPasswordOfAPackSaysWhatIsMissingAndPrintsNothing(t *testing.T) {
	data := dataWithKey(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--pack", "harbor", "--data", data}, `the catalog has no pack "harbor"`},
		{[]string{"--pack", "paperboat", "--data", data}, "has no generated input"},
		{[]string{"--pack", "connect", "--input", "license-key", "--data", data},
			"give the input of the pack connect with --input: one of admin-password"},
		{[]string{"--pack", "connect", "--data", t.TempDir()}, "has no broker.key"},
		{[]string{"--pack", "connect", "--cloud", "aws", "--data", data},
			"name the environment: --env NAME"},
	} {
		var out bytes.Buffer
		err := runPassword(append(c.args, "--source", "../.."), &out)
		if err == nil || !strings.Contains(err.Error(), c.want) || out.Len() != 0 {
			t.Errorf("%v: printed %q, error %v; want nothing and %q", c.args, out.String(),
				err, c.want)
		}
	}
}
