package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/statik/site-reliability-clanker/internal/api"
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
	slackAPIURLEnv    = "CLANKER_SLACK_API_URL"
	teamsAppIDEnv     = "CLANKER_TEAMS_APP_ID"
	teamsAppSecretEnv = "CLANKER_TEAMS_APP_SECRET"
	teamsTenantIDEnv  = "CLANKER_TEAMS_TENANT_ID"
)

// chatApps holds the shared part of the chat approval and the adapter of each platform
// that is configured.
type chatApps struct {
	service *chatops.Service
	slack   *chatops.Slack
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

// buildChat makes the chat apps that the settings ask for. Chat approval needs the sign-in,
// because a person links a chat account through it.
func buildChat(c *components, o options) (*chatApps, error) {
	slack, err := platformSettings("Slack", slackBotTokenEnv, slackAppTokenEnv, slackChannelEnv)
	if err != nil {
		return nil, err
	}
	teams, err := platformSettings("Teams", teamsAppIDEnv, teamsAppSecretEnv, teamsTenantIDEnv)
	if err != nil {
		return nil, err
	}
	if slack == nil && teams == nil {
		return nil, nil
	}
	if slack != nil {
		slack[slackAPIURLEnv] = strings.TrimSuffix(strings.TrimSpace(os.Getenv(slackAPIURLEnv)), "/")
	}
	signIn, err := loadSignIn(o)
	if err != nil {
		return nil, err
	}
	if signIn == nil {
		return nil, errors.New("a chat app is configured and the sign-in is not: a person " +
			"links a chat account through the sign-in. Set " + issuerEnv + ", " + clientIDEnv +
			", " + clientSecretEnv + ", " + publicURLEnv + " and " + adminEmailEnv +
			", or remove the settings of the chat app")
	}
	return newChatApps(chatops.New(c.db, c.orch, c.log, signIn.provider.PublicURL), slack, teams)
}

// newChatApps makes the adapter of each platform that has settings.
func newChatApps(service *chatops.Service, slack, teams map[string]string) (*chatApps, error) {
	apps := &chatApps{service: service}
	var err error
	if slack != nil {
		apps.slack, err = chatops.NewSlack(service, chatops.SlackConfig{
			BotToken: slack[slackBotTokenEnv], AppToken: slack[slackAppTokenEnv],
			Channel: slack[slackChannelEnv], APIURL: slack[slackAPIURLEnv]})
		if err != nil {
			return nil, err
		}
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
// the place of the webhook of its platform, so that one event gives one message there.
func (a *chatApps) adapters(slack, teams notify.Adapter) (notify.Adapter, notify.Adapter) {
	if a != nil && a.slack != nil {
		slack = a.slack
	}
	if a != nil && a.teams != nil {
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
	if a.slack != nil {
		slack.Go(func() { a.slack.Run(ctx) })
	}
	a.service.Run(ctx)
	slack.Wait()
}

// serve adds the endpoint of Teams and the link page to the API. The link page is below
// /auth/ and asks for a browser session itself. Slack has no endpoint: its clicks come over
// the Socket Mode connection that the core opens.
func (a *chatApps) serve(server *api.Server, sessions *signin.Service) {
	a.service.Sessions = sessions
	auth := http.NewServeMux()
	auth.Handle("/auth/chat-link", a.service.LinkHandler())
	auth.Handle("/auth/", server.SignIn)
	server.SignIn = auth
	if a.teams != nil {
		server.Teams = a.teams
	}
}
