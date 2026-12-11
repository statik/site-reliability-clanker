package chatops

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// The app manifest of the Slack app. The keys follow the reference of the app manifest
// (https://docs.slack.dev/reference/app-manifest), and the link that creates an app with it
// follows "Configuring apps with app manifests"
// (https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests). The file
// ops/chat/slack/manifest.yaml is this manifest for the environment local.

// slackNameLimit is the longest name of an app that Slack takes (display_information.name).
const slackNameLimit = 35

// slackCreateApp is the page of Slack that creates an app from the manifest in its query.
const slackCreateApp = "https://api.slack.com/apps?new_app=1&manifest_json="

// slackBotScopes are the scopes of the bot: post, list the public and the private channels
// for the picker, join a public channel, and read a mention of the app.
var slackBotScopes = []string{"chat:write", "channels:read", "groups:read", "channels:join",
	"app_mentions:read"}

// slackBotEvents are the events of the app: a mention of the app, and the end of its install
// or of its tokens, which stop it.
var slackBotEvents = []string{"app_mention", "app_uninstalled", "tokens_revoked"}

// SlackManifest is the app manifest of the Slack app.
type SlackManifest struct {
	Metadata    manifestMetadata    `json:"_metadata"`
	Display     manifestDisplay     `json:"display_information"`
	Features    manifestFeatures    `json:"features"`
	OAuthConfig manifestOAuthConfig `json:"oauth_config"`
	Settings    manifestSettings    `json:"settings"`
}

type manifestMetadata struct {
	MajorVersion int `json:"major_version"`
	MinorVersion int `json:"minor_version"`
}

type manifestDisplay struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type manifestFeatures struct {
	BotUser manifestBotUser `json:"bot_user"`
}

type manifestBotUser struct {
	DisplayName  string `json:"display_name"`
	AlwaysOnline bool   `json:"always_online"`
}

type manifestOAuthConfig struct {
	Scopes manifestScopes `json:"scopes"`
}

type manifestScopes struct {
	Bot []string `json:"bot"`
}

// manifestSettings has no request URL: the control plane opens the Socket Mode connection.
type manifestSettings struct {
	EventSubscriptions manifestEvents        `json:"event_subscriptions"`
	Interactivity      manifestInteractivity `json:"interactivity"`
	OrgDeployEnabled   bool                  `json:"org_deploy_enabled"`
	SocketModeEnabled  bool                  `json:"socket_mode_enabled"`
	TokenRotation      bool                  `json:"token_rotation_enabled"`
}

type manifestEvents struct {
	BotEvents []string `json:"bot_events"`
}

type manifestInteractivity struct {
	IsEnabled bool `json:"is_enabled"`
}

// NewSlackManifest returns the manifest of the Slack app of an environment. The app and its
// bot user carry the name of the environment, so that two environments in one workspace
// differ.
func NewSlackManifest(env string) SlackManifest {
	name := slackAppName(env)
	return SlackManifest{
		Metadata: manifestMetadata{MajorVersion: 2, MinorVersion: 1},
		Display: manifestDisplay{Name: name,
			Description: "Requests for approval of infrastructure changes"},
		Features:    manifestFeatures{BotUser: manifestBotUser{DisplayName: name}},
		OAuthConfig: manifestOAuthConfig{Scopes: manifestScopes{Bot: slackBotScopes}},
		Settings: manifestSettings{
			EventSubscriptions: manifestEvents{BotEvents: slackBotEvents},
			Interactivity:      manifestInteractivity{IsEnabled: true},
			SocketModeEnabled:  true,
		},
	}
}

// slackAppName is "S.R.C. <env>", cut to the limit of Slack.
func slackAppName(env string) string {
	name := strings.TrimSpace("S.R.C. " + strings.TrimSpace(env))
	if runes := []rune(name); len(runes) > slackNameLimit {
		name = strings.TrimSpace(string(runes[:slackNameLimit]))
	}
	return name
}

// SlackAppManifest is the manifest of the Slack app of this control plane, and the link that
// opens the creation of an app with it in Slack.
type SlackAppManifest struct {
	Manifest  SlackManifest `json:"manifest"`
	CreateURL string        `json:"create_url"`
}

// CreateURL returns the link that creates an app from the manifest. The JSON is URL-encoded
// with %20 for a space, which every decoder of a query reads as a space.
func (m SlackManifest) CreateURL() (string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("encode the Slack app manifest: %w", err)
	}
	return slackCreateApp + strings.ReplaceAll(url.QueryEscape(string(raw)), "+", "%20"), nil
}

// Manifest returns the manifest of the Slack app of this control plane and its link.
func (m *SlackControl) Manifest() (SlackAppManifest, error) {
	manifest := NewSlackManifest(m.env)
	link, err := manifest.CreateURL()
	if err != nil {
		return SlackAppManifest{}, err
	}
	return SlackAppManifest{Manifest: manifest, CreateURL: link}, nil
}
