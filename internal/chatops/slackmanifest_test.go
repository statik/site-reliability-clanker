package chatops

import (
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// canonical returns a value as JSON with the keys of each object sorted.
func canonical(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	sorted, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return string(sorted)
}

func TestTheManifestFileIsTheManifestOfTheCore(t *testing.T) {
	raw, err := os.ReadFile("../../ops/chat/slack/manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file any
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if got, want := canonical(t, file), canonical(t, NewSlackManifest("local")); got != want {
		t.Errorf("ops/chat/slack/manifest.yaml is not the manifest of the core for local:\n"+
			"file %s\ncore %s", got, want)
	}
}

func TestTheManifestUsesSocketModeWithNoRequestURL(t *testing.T) {
	manifest := NewSlackManifest("prod")
	text := canonical(t, manifest)
	for _, want := range []string{`"socket_mode_enabled":true`, `"org_deploy_enabled":false`,
		`"interactivity":{"is_enabled":true}`, `"token_rotation_enabled":false`} {
		check(t, strings.Contains(text, want), "the manifest has no %s: %s", want, text)
	}
	check(t, !strings.Contains(text, "request_url"), "the manifest has a request URL: %s", text)
	bot := manifest.OAuthConfig.Scopes.Bot
	check(t, slices.Equal(bot, []string{"chat:write", "channels:read", "groups:read",
		"channels:join", "app_mentions:read"}), "the bot scopes: %v", bot)
	events := manifest.Settings.EventSubscriptions.BotEvents
	check(t, slices.Equal(events, []string{"app_mention", "app_uninstalled", "tokens_revoked"}),
		"the bot events: %v", events)
}

func TestTheNameOfTheAppNamesTheEnvironmentWithinTheLimitOfSlack(t *testing.T) {
	cases := map[string]string{
		"prod":                  "S.R.C. prod",
		"":                      "S.R.C.",
		" test ":                "S.R.C. test",
		strings.Repeat("e", 40): "S.R.C. " + strings.Repeat("e", slackNameLimit-7),
		strings.Repeat("é", 40): "S.R.C. " + strings.Repeat("é", slackNameLimit-7),
	}
	for env, want := range cases {
		manifest := NewSlackManifest(env)
		got := manifest.Display.Name
		check(t, got == want && manifest.Features.BotUser.DisplayName == want &&
			utf8.RuneCountInString(got) <= slackNameLimit, "the name for %q: %q, want %q", env,
			got, want)
	}
}

func TestTheCreateLinkOpensSlackWithTheManifest(t *testing.T) {
	manifest := NewSlackManifest("prod")
	link, err := manifest.CreateURL()
	if err != nil {
		t.Fatal(err)
	}
	check(t, strings.HasPrefix(link, "https://api.slack.com/apps?new_app=1&manifest_json=") &&
		!strings.Contains(link, "+") && strings.Contains(link, "S.R.C.%20prod"),
		"the link: %s", link)
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	var carried SlackManifest
	if err := json.Unmarshal([]byte(parsed.Query().Get("manifest_json")), &carried); err != nil {
		t.Fatalf("the link carries no manifest: %v", err)
	}
	check(t, canonical(t, carried) == canonical(t, manifest), "the link carries %+v", carried)
}
