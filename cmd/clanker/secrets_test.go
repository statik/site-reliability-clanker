package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

func TestRegisterSecretsGivesTheValuesToTheScrubber(t *testing.T) {
	settings := map[string]string{
		clientSecretEnv:      "oidc-client-value-01",
		slackBotTokenEnv:     " chat-bot-value-02 ",
		slackAppTokenEnv:     "chat-app-value-05",
		"OPENROUTER_API_KEY": "model-key-value-03",
		publicURLEnv:         "https://clanker.example.com",
	}
	key := []byte("signing key bytes of the broker!")
	held := secrets{databaseURL: "postgres://core:db-pass-value-04@db:5432/clanker",
		signingKey: key}
	registerSecrets(held, func(name string) string { return settings[name] })
	text := strings.Join([]string{"| oidc-client-value-01 |", "run with chat-bot-value-02",
		"socket chat-app-value-05",
		"key model-key-value-03.", "db-pass-value-04", base64.StdEncoding.EncodeToString(key),
		"see https://clanker.example.com"}, " ; ")
	want := strings.Join([]string{"| [REDACTED] |", "run with [REDACTED]", "socket [REDACTED]",
		"key [REDACTED].",
		"[REDACTED]", "[REDACTED]", "see https://clanker.example.com"}, " ; ")
	if got := scrub.Text(text); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// unsetOwnSettings removes the settings that the core writes itself from the environment
// for the time of the test.
func unsetOwnSettings(t *testing.T) {
	t.Helper()
	for _, name := range ownsettings.Names() {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// wantSettings checks the settings of the environment: a name with "" must not be set.
func wantSettings(t *testing.T, want map[string]string) {
	t.Helper()
	for name, value := range want {
		got, set := os.LookupEnv(name)
		if value == "" && set {
			t.Errorf("%s = %q, want no setting", name, got)
		}
		if value != "" && got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
}

// writeSettings puts the settings with the writer of the local target.
func writeSettings(t *testing.T, writer ownsettings.Writer, settings map[string]string) {
	t.Helper()
	for name, value := range settings {
		if err := writer.Put(t.Context(), name, value); err != nil {
			t.Fatal(err)
		}
	}
}

// On the local target the core reads the settings that its writer puts into secrets.env of
// the data directory, and starts without one that the writer cleared.
func TestTheLocalCoreReadsTheSettingsThatItWritesItself(t *testing.T) {
	dir := t.TempDir()
	unsetOwnSettings(t)
	writer := ownsettings.NewFile(dir)
	written := map[string]string{slackChannelEnv: "C0123456789", slackBotTokenEnv: "xoxb-1-2-abc"}
	writeSettings(t, writer, written)
	if err := loadEnvFiles(options{dataDir: dir}); err != nil {
		t.Fatal(err)
	}
	wantSettings(t, written)
	if err := writer.Clear(t.Context(), slackBotTokenEnv); err != nil {
		t.Fatal(err)
	}
	unsetOwnSettings(t)
	if err := loadEnvFiles(options{dataDir: dir}); err != nil {
		t.Fatal(err)
	}
	wantSettings(t, map[string]string{slackChannelEnv: "C0123456789", slackBotTokenEnv: ""})
}

// A line of secrets.env with the placeholder of the home stack on AWS is no setting either.
func TestThePlaceholderInSecretsEnvIsNoSetting(t *testing.T) {
	dir := t.TempDir()
	unsetOwnSettings(t)
	line := slackAppTokenEnv + "=" + ownsettings.Placeholder + "\n"
	if err := os.WriteFile(filepath.Join(dir, "secrets.env"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := loadEnvFiles(options{dataDir: dir}); err != nil {
		t.Fatal(err)
	}
	wantSettings(t, map[string]string{slackAppTokenEnv: ""})
}
