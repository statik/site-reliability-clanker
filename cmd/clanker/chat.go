package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/statik/site-reliability-clanker/internal/api"
	"github.com/statik/site-reliability-clanker/internal/awsparams"
	"github.com/statik/site-reliability-clanker/internal/chatops"
	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/signin"
)

// The settings of the chat apps. With the three settings of a platform, people approve a
// tier T2 change inside that platform, and the app takes the place of the webhook. Without
// them the platform gets the webhook message with a link, as before.
//
// The two Slack tokens and the app secret of Teams are secrets: on a cloud account they
// must come from a secret store and not from the environment of the image. The core may
// write the three settings of Slack itself (internal/ownsettings).
const (
	// slackBotTokenEnv (xoxb-) posts the messages. slackAppTokenEnv (xapp-) is the app-level
	// token that opens the Socket Mode connection, where the clicks come.
	slackBotTokenEnv = ownsettings.SlackBotToken
	slackAppTokenEnv = ownsettings.SlackAppToken
	slackChannelEnv  = ownsettings.SlackChannel
	// slackAPIURLEnv is the address of the Slack Web API. It is for a check with a stand-in
	// for Slack. Empty selects the real Slack.
	slackAPIURLEnv = "CLANKER_SLACK_API_URL"
	// slackTestAsksEnv lowers the number of questions that a person can ask in chat in an
	// hour, for a check with a stand-in for Slack. The core takes it only with
	// slackAPIURLEnv on the loopback interface, and Parameter Store and Secret Manager
	// cannot give it.
	slackTestAsksEnv  = "CLANKER_TEST_SLACK_ASKS_PER_HOUR"
	teamsAppIDEnv     = "CLANKER_TEAMS_APP_ID"
	teamsAppSecretEnv = "CLANKER_TEAMS_APP_SECRET"
	teamsTenantIDEnv  = "CLANKER_TEAMS_TENANT_ID"
)

// chatApps holds the shared part of the chat approval, the control of the Slack app and the
// adapter of Teams when it is configured.
type chatApps struct {
	service *chatops.Service
	slack   *chatops.SlackControl
	teams   *chatops.Teams
}

// platformSettings reads the settings of one platform. It returns nil when none is set,
// and an error when only some are set.
func platformSettings(platform string, names ...string) (map[string]string, error) {
	values := map[string]string{}
	missing := []string{}
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			values[name] = value
		} else {
			missing = append(missing, name)
		}
	}
	if len(values) == 0 {
		return nil, nil
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("the %s app is configured in part: set also %s, or remove the "+
			"other settings of the app", platform, strings.Join(missing, ", "))
	}
	return values, nil
}

// buildChat makes the chat apps. Chat approval needs the sign-in, because a person links a
// chat account through it. With the sign-in an admin can set up Slack while the control
// plane runs, so the control of the Slack app exists also with no Slack settings.
func buildChat(c *components, o options) (*chatApps, error) {
	slack, err := platformSettings("Slack", slackBotTokenEnv, slackAppTokenEnv, slackChannelEnv)
	if err != nil {
		return nil, err
	}
	teams, err := platformSettings("Teams", teamsAppIDEnv, teamsAppSecretEnv, teamsTenantIDEnv)
	if err != nil {
		return nil, err
	}
	signIn, err := loadSignIn(o)
	if err != nil {
		return nil, err
	}
	if signIn == nil && slack == nil && teams == nil {
		return nil, nil
	}
	if signIn == nil {
		return nil, errors.New("a chat app is configured and the sign-in is not: a person " +
			"links a chat account through the sign-in. Set " + issuerEnv + ", " + clientIDEnv +
			", " + clientSecretEnv + ", " + publicURLEnv + " and " + adminEmailEnv +
			", or remove the settings of the chat app")
	}
	writer, err := ownSettingsWriter(o)
	if err != nil {
		return nil, err
	}
	service := chatops.New(c.db, c.orch, c.log, signIn.provider.PublicURL)
	apiURL := strings.TrimSuffix(strings.TrimSpace(os.Getenv(slackAPIURLEnv)), "/")
	return newChatApps(service, chatops.SlackSettings{Saved: slackConfig(slack),
		APIURL: apiURL, Writer: writer, Env: o.env}, teams)
}

// slackConfig returns the Slack app of the settings, or nil.
func slackConfig(settings map[string]string) *chatops.SlackConfig {
	if settings == nil {
		return nil
	}
	return &chatops.SlackConfig{BotToken: settings[slackBotTokenEnv],
		AppToken: settings[slackAppTokenEnv], Channel: settings[slackChannelEnv]}
}

// ownSettingsWriter returns the writer of the Slack settings of the target: secrets.env of
// the data directory, Parameter Store below the path of the settings on AWS, or Secret
// Manager on Google Cloud. Nil when the control plane has no such store.
func ownSettingsWriter(o options) (ownsettings.Writer, error) {
	switch o.cloud {
	case "local":
		if o.dataDir != "" {
			return localSettingsWriter(o.dataDir)
		}
	case "aws":
		path, region := os.Getenv(parameterPathEnv), os.Getenv(regionEnv)
		if path != "" && region != "" && o.aws.writer != nil {
			return ownsettings.Parameters{API: o.aws.writer(region), Path: path,
				KeyID: awsparams.SettingsKey(o.env)}, nil
		}
	case "gcp":
		return o.gcp.settings, nil
	}
	return nil, nil
}

// localSettingsWriter returns secrets.env of the data directory, or nil when the
// environment of the process or the .env of the checkout sets a Slack setting: such a
// setting wins over secrets.env at each start, so a change that the core wrote would not
// last, and Disconnect would not hold. A value of the environment that is the value in
// secrets.env counts as read from secrets.env.
func localSettingsWriter(dataDir string) (ownsettings.Writer, error) {
	stored, err := readEnvFile(filepath.Join(dataDir, ownsettings.FileName))
	if err != nil {
		return nil, err
	}
	pinned := []string{}
	for _, name := range ownsettings.Names() {
		if value := os.Getenv(name); value != "" && value != stored[name] {
			pinned = append(pinned, name)
		}
	}
	if len(pinned) > 0 {
		slog.Warn("the Slack settings cannot change while the control plane runs: the "+
			"environment sets them, and it wins over secrets.env", "settings", pinned)
		return nil, nil
	}
	return ownsettings.NewFile(dataDir), nil
}

// testAsksPerHour reads the setting of the checks that lowers the number of questions in
// chat, or returns 0 when it is not set. It refuses a value that is not a number from 1 to
// the limit, and a Slack that is not a stand-in on this machine.
func testAsksPerHour(getenv func(string) string) (int, error) {
	raw := strings.TrimSpace(getenv(slackTestAsksEnv))
	if raw == "" {
		return 0, nil
	}
	if err := checkLoopback(getenv(slackAPIURLEnv)); err != nil {
		return 0, fmt.Errorf("%s is for a check with a stand-in for Slack only, and needs %s: "+
			"%w", slackTestAsksEnv, slackAPIURLEnv, err)
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > chatops.AskLimit {
		return 0, fmt.Errorf("%s must be a number from 1 to %d, not %q", slackTestAsksEnv,
			chatops.AskLimit, raw)
	}
	return limit, nil
}

// newChatApps makes the control of the Slack app, and the adapter of Teams when it has
// settings.
func newChatApps(service *chatops.Service, slack chatops.SlackSettings,
	teams map[string]string) (*chatApps, error) {
	apps := &chatApps{service: service}
	var err error
	if service.AsksPerHour, err = testAsksPerHour(os.Getenv); err != nil {
		return nil, err
	}
	if apps.slack, err = chatops.NewSlackControl(service, slack); err != nil {
		return nil, err
	}
	if teams != nil {
		apps.teams, err = chatops.NewTeams(service, chatops.TeamsConfig{
			AppID: teams[teamsAppIDEnv], AppSecret: teams[teamsAppSecretEnv],
			TenantID: teams[teamsTenantIDEnv]})
		if err != nil {
			return nil, err
		}
	}
	return apps, nil
}

// adapters returns the adapter of Slack and of Teams for the notifier. A chat app takes
// the place of the webhook of its platform, so that one event gives one message there. The
// control of the Slack app sends with the webhook while no app runs.
func (a *chatApps) adapters(slack, teams notify.Adapter) (notify.Adapter, notify.Adapter) {
	if a == nil {
		return slack, teams
	}
	a.slack.Webhook = slack
	slack = a.slack
	if a.teams != nil {
		teams = a.teams
	}
	return slack, teams
}

// run keeps the Socket Mode connection of the Slack app and the posted requests up to date
// until ctx ends. It does nothing when no chat app is configured.
func (a *chatApps) run(ctx context.Context) {
	if a == nil {
		return
	}
	var slack sync.WaitGroup
	slack.Go(func() { a.slack.Run(ctx) })
	a.service.Run(ctx)
	slack.Wait()
}

// serve adds the endpoint of Teams, the link page and the Slack settings to the API, and
// gives the agent of the API to the questions in chat. The link page is below /auth/ and
// asks for a browser session itself. Slack has no endpoint: its clicks come over the Socket
// Mode connection that the core opens.
func (a *chatApps) serve(server *api.Server, sessions *signin.Service) {
	a.service.Sessions = sessions
	if server.Agent != nil {
		a.service.Asker = server.Agent
	}
	server.Slack = a.slack
	auth := http.NewServeMux()
	auth.Handle("/auth/chat-link", a.service.LinkHandler())
	auth.Handle("/auth/", server.SignIn)
	server.SignIn = auth
	if a.teams != nil {
		server.Teams = a.teams
	}
}
