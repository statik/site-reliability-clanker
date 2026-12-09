package ownsettings_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
)

const botSecret = "clanker-test-env-CLANKER_SLACK_BOT_TOKEN"

// A setting on Google Cloud is a new version of the secret that the home stack made, which
// the core reads when it starts. The write makes no secret and sets no policy.
func TestPutAddsAVersionThatTheCoreReads(t *testing.T) {
	p := &gcptest.Project{Secrets: homeSecrets()}
	writer := secrets(t, p)
	if err := writer.Put(t.Context(), ownsettings.SlackBotToken, botToken); err != nil {
		t.Fatal(err)
	}
	settings, err := gcpsecrets.Load(t.Context(), writer.Service, gcptest.DefaultID, "test-env")
	if err != nil {
		t.Fatal(err)
	}
	if settings[ownsettings.SlackBotToken] != botToken || len(settings) != 1 {
		t.Errorf("the core reads %q", settings)
	}
	for _, method := range []string{"secretmanager.secrets.create",
		"secretmanager.secrets.setIamPolicy", "secretmanager.secrets.delete"} {
		if calls := p.Calls(method); len(calls) != 0 {
			t.Errorf("%s: %+v", method, calls)
		}
	}
}

// Clear destroys the versions, and the core then starts without the setting.
func TestClearDestroysTheVersionsAndTheCoreStartsWithoutTheSetting(t *testing.T) {
	p := &gcptest.Project{Secrets: homeSecrets()}
	p.Secrets[botSecret] = []byte(botToken)
	writer := secrets(t, p)
	if err := writer.Clear(t.Context(), ownsettings.SlackBotToken); err != nil {
		t.Fatal(err)
	}
	if value, found := p.Secret(botSecret); !found || value != nil {
		t.Errorf("the secret holds %q, found %t: want the secret with no value", value, found)
	}
	if calls := p.Calls("secretmanager.secrets.versions.destroy"); len(calls) != 1 {
		t.Errorf("%d versions destroyed, want 1", len(calls))
	}
	settings, err := gcpsecrets.Load(t.Context(), writer.Service, gcptest.DefaultID, "test-env")
	if err != nil || len(settings) != 0 {
		t.Errorf("the core reads %q, error %v: want no setting", settings, err)
	}
	if err := writer.Clear(t.Context(), ownsettings.SlackBotToken); err != nil {
		t.Errorf("a second Clear: %v", err)
	}
}

// A refused version names the secret, and the error does not hold the value even when the
// answer of Google repeats it.
func TestAFailedWriteOnGoogleCloudHidesTheValue(t *testing.T) {
	p := &gcptest.Project{Secrets: homeSecrets()}
	writer := secrets(t, p)
	p.Fail("secretmanager.secrets.addVersion", gcptest.Error{Status: http.StatusForbidden,
		Reason: "forbidden", Message: "Permission denied on the payload " + botToken})
	err := writer.Put(t.Context(), ownsettings.SlackBotToken, botToken)
	if err == nil || strings.Contains(err.Error(), botToken) ||
		!strings.Contains(err.Error(), "add a version to the secret "+botSecret) {
		t.Errorf("Put() = %v", err)
	}
	if value, _ := p.Secret(botSecret); value != nil {
		t.Errorf("the secret holds %q", value)
	}
}

// Without the secret of the home stack the write fails with what to do, and makes nothing.
func TestAWriteOnGoogleCloudNeedsTheSecretOfTheHomeStack(t *testing.T) {
	p := &gcptest.Project{}
	err := secrets(t, p).Put(t.Context(), ownsettings.SlackChannel, "C0123456789")
	if err == nil || !strings.Contains(err.Error(), "the home stack makes it") {
		t.Errorf("Put() = %v", err)
	}
	if _, found := p.Secret("clanker-test-env-CLANKER_SLACK_CHANNEL"); found {
		t.Error("the write made the secret")
	}
}

func TestAFailedClearOnGoogleCloudSaysWhichVersion(t *testing.T) {
	p := &gcptest.Project{Secrets: homeSecrets()}
	p.Secrets[botSecret] = []byte(botToken)
	writer := secrets(t, p)
	p.Fail("secretmanager.secrets.versions.destroy", gcptest.Error{
		Status: http.StatusForbidden, Reason: "forbidden", Message: "Permission denied"})
	err := writer.Clear(t.Context(), ownsettings.SlackBotToken)
	if err == nil || !strings.Contains(err.Error(), "destroy the version") {
		t.Errorf("Clear() = %v", err)
	}
}
