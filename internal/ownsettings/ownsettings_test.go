package ownsettings_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

const (
	botToken = "xoxb-1234-5678-abcdefGHIJ"
	path     = "/src/test-env"
	keyAlias = "alias/clanker-test-env-settings"
)

// parameters returns the writer on AWS against a stand-in of Systems Manager.
func parameters(t *testing.T, account *awstest.Account) ownsettings.Parameters {
	t.Helper()
	awstest.Start(t, account)
	client := ssm.New(ssm.Options{Region: "us-west-2",
		BaseEndpoint: aws.String(os.Getenv("AWS_ENDPOINT_URL")),
		Credentials:  credentials.NewStaticCredentialsProvider("AKIDCORE", "secret", "")})
	return ownsettings.Parameters{API: client, Path: path, KeyID: keyAlias}
}

// secrets returns the writer on Google Cloud against a stand-in of Secret Manager.
func secrets(t *testing.T, p *gcptest.Project) ownsettings.Secrets {
	t.Helper()
	gcptest.Start(t, p)
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "core-token"})
	service, err := gcpsecrets.NewService(t.Context(), source, p.URL()+"/secretmanager/")
	if err != nil {
		t.Fatal(err)
	}
	return ownsettings.Secrets{Service: service, Project: gcptest.DefaultID, Env: "test-env"}
}

// homeSecrets are the three secrets that the home stack on Google Cloud makes, with no
// version.
func homeSecrets() map[string][]byte {
	made := map[string][]byte{}
	for _, name := range ownsettings.Names() {
		made["clanker-test-env-"+name] = nil
	}
	return made
}

// writers returns each writer, and a function that counts the calls that its store got.
func writers(t *testing.T) map[string]struct {
	writer ownsettings.Writer
	calls  func() int
} {
	t.Helper()
	account := &awstest.Account{}
	project := &gcptest.Project{Secrets: homeSecrets()}
	dir := t.TempDir()
	file := ownsettings.NewFile(dir)
	return map[string]struct {
		writer ownsettings.Writer
		calls  func() int
	}{
		"aws": {parameters(t, account), func() int { return len(account.Calls()) }},
		"gcp": {secrets(t, project), func() int { return len(project.Calls("")) }},
		"local": {file, func() int {
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			return len(entries)
		}},
	}
}

// Each writer refuses another name and a value that a store would not give back as it is,
// before any call of its store. No error holds the value.
func TestEachWriterRefusesAnotherNameAndABadValueBeforeAnyCall(t *testing.T) {
	refused := []struct{ name, value, says string }{
		{"CLANKER_SIGNING_KEY", "a-key", `cannot write the setting "CLANKER_SIGNING_KEY"`},
		{"PATH", "bin", `cannot write the setting "PATH"`},
		{"clanker_slack_bot_token", botToken, "it writes only CLANKER_SLACK_APP_TOKEN, " +
			"CLANKER_SLACK_BOT_TOKEN, CLANKER_SLACK_CHANNEL"},
		{ownsettings.SlackBotToken, "", "is empty"},
		{ownsettings.SlackBotToken, ownsettings.Placeholder, "not a letter"},
		{ownsettings.SlackBotToken, botToken + "\nPATH=bin", "not a letter"},
		{ownsettings.SlackBotToken, " " + botToken, "not a letter"},
		{ownsettings.SlackChannel, `"C0123"`, "not a letter"},
		{ownsettings.SlackChannel, strings.Repeat("C", 4097), "4097 bytes"},
	}
	for target, w := range writers(t) {
		for _, c := range refused {
			err := w.writer.Put(t.Context(), c.name, c.value)
			wantRefusal(t, target+": Put("+c.name+")", err, c.says, c.value)
		}
		for _, name := range []string{"CLANKER_SIGNING_KEY", ""} {
			err := w.writer.Clear(t.Context(), name)
			wantRefusal(t, target+": Clear("+name+")", err, "cannot write the setting", "")
		}
		if calls := w.calls(); calls != 0 {
			t.Errorf("%s: the store got %d calls", target, calls)
		}
	}
}

// wantRefusal checks that err says what it must, and does not hold the value.
func wantRefusal(t *testing.T, call string, err error, says, value string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), says) {
		t.Errorf("%s = %v, want %q", call, err, says)
		return
	}
	if value != "" && strings.Contains(err.Error(), value) {
		t.Errorf("%s: the error holds the value: %v", call, err)
	}
}

func TestOnlyTheThreeSettingsOfSlackAreWritable(t *testing.T) {
	want := []string{"CLANKER_SLACK_APP_TOKEN", "CLANKER_SLACK_BOT_TOKEN", "CLANKER_SLACK_CHANNEL"}
	if got := ownsettings.Names(); !slices.Equal(got, want) {
		t.Fatalf("Names() = %q, want %q", got, want)
	}
	ownsettings.Names()[0] = "PATH"
	if ownsettings.Names()[0] != want[0] {
		t.Error("a caller changed the names")
	}
}

// The placeholder of the home stack on AWS and an empty value are no setting, only for the
// settings that the core writes.
func TestThePlaceholderAndAnEmptyValueAreNoSetting(t *testing.T) {
	for _, c := range []struct {
		name, value string
		notSet      bool
	}{
		{ownsettings.SlackBotToken, ownsettings.Placeholder, true},
		{ownsettings.SlackAppToken, "", true},
		{ownsettings.SlackChannel, "  ", true},
		{ownsettings.SlackBotToken, botToken, false},
		{"CLANKER_AWS_BOOTSTRAP", ownsettings.Placeholder, false},
		{"CLANKER_ADMIN_EMAIL", "", false},
	} {
		if got := ownsettings.NotSet(c.name, c.value); got != c.notSet {
			t.Errorf("NotSet(%s, %q) = %t", c.name, c.value, got)
		}
	}
}

// The writers are the one interface of the three targets.
var (
	_ ownsettings.Writer = ownsettings.Parameters{}
	_ ownsettings.Writer = ownsettings.Secrets{}
	_ ownsettings.Writer = (*ownsettings.File)(nil)
)
