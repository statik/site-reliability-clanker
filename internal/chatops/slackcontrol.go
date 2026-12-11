package chatops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
)

// SlackControl runs the Slack app of the control plane and changes it while the control
// plane runs, with no restart. Save turns the app on, Replace tokens (a new check and Save)
// and Change channel swap it, and Disconnect turns it off. Check keeps two pasted tokens in
// memory for draftLife under the ID of a draft, and writes nothing.
//
// SlackControl is the notify.Adapter of the channel "slack": it sends with the app while the
// app runs, and else with the webhook of Slack, if there is one.
type SlackControl struct {
	service *Service
	apiURL  string
	writer  ownsettings.Writer
	// env is the name of the environment, which the manifest of the app carries.
	env   string
	conns *connCount
	// Webhook is the adapter of the Slack webhook, or nil. Set it before Run.
	Webhook notify.Adapter
	// tune changes the times of the connection of each app that runs, for a test.
	tune func(*socket)

	// changing lets one change of the settings run at a time.
	changing sync.Mutex

	mu sync.Mutex
	// ctx is the context of Run, nil before Run.
	ctx   context.Context
	saved *savedApp
	live  *runningApp
	// stopped says why the saved app does not run, or is "".
	stopped string
	draft   *slackDraft
	test    *slackTest
	// ending are the apps that stopped while they ran. Run waits for them at its end.
	ending []*runningApp
}

// draftLife is how long the tokens of a check stay in memory.
const draftLife = 15 * time.Minute

// Kinds of refusal of a change of the Slack settings.
var (
	// ErrSlackInput is a token, a channel or an app that Slack or the settings refuse.
	ErrSlackInput = errors.New("refused")
	// ErrSlackDraft is a check of the tokens that is over or unknown.
	ErrSlackDraft = errors.New("no such check")
	// ErrSlackState is an action that the state of Slack does not allow now.
	ErrSlackState = errors.New("not now")
)

// slackRefusal is a refusal of one kind. Its text is the text of err alone.
type slackRefusal struct{ kind, err error }

func (r slackRefusal) Error() string   { return r.err.Error() }
func (r slackRefusal) Unwrap() []error { return []error{r.kind, r.err} }

func refusalOf(kind error, format string, args ...any) error {
	return slackRefusal{kind: kind, err: fmt.Errorf(format, args...)}
}

// fromSlack marks a refusal of Slack as ErrSlackInput, and leaves another error as it is.
func fromSlack(err error) error {
	if slackCode(err) != "" {
		return slackRefusal{kind: ErrSlackInput, err: err}
	}
	return err
}

// SlackSettings is what SlackControl starts with.
type SlackSettings struct {
	// Saved is the app of the settings at start, or nil.
	Saved *SlackConfig
	// APIURL is the address of the Web API. Empty selects the real one.
	APIURL string
	// Writer writes the three settings of Slack. Nil means that this control plane cannot
	// write them: Save, Change channel and Disconnect refuse.
	Writer ownsettings.Writer
	// Env is the name of the environment, which the manifest of the app carries.
	Env string
}

// savedApp is the app of the settings.
type savedApp struct {
	config   SlackConfig
	identity slackIdentity
	channel  SlackChannel
	// revoked is set when the bot token is revoked and the settings are still to clear.
	revoked bool
}

// runningApp is an app whose Socket Mode connection runs.
type runningApp struct {
	slack  *Slack
	cancel context.CancelFunc
	done   chan struct{}
}

// stop ends the app and waits for its connection. A nil app does nothing.
func (a *runningApp) stop() {
	if a == nil {
		return
	}
	a.cancel()
	<-a.done
}

// slackDraft is a check of two tokens. While a test of the draft waits for its click, its
// app runs as trial in the channel of the test.
type slackDraft struct {
	id          string
	config      SlackConfig
	identity    slackIdentity
	connections int
	own         int
	expires     time.Time
	timer       *time.Timer
	trial       *runningApp
}

// slackTest is a test message with Confirm.
type slackTest struct {
	id       string
	channel  SlackChannel
	identity slackIdentity
	by       orchestrator.User
	sentAt   time.Time
	// clicked is the account that clicked Confirm first, and clickedAt its time.
	clicked   *Account
	clickedAt time.Time
}

// NewSlackControl returns the control of the Slack app. It refuses saved tokens of the
// wrong kind, so that the control plane does not start with them.
func NewSlackControl(service *Service, settings SlackSettings) (*SlackControl, error) {
	m := &SlackControl{service: service, apiURL: settings.APIURL, writer: settings.Writer,
		env: settings.Env, conns: &connCount{}}
	if saved := settings.Saved; saved != nil {
		if err := checkSlackTokens(saved.BotToken, saved.AppToken); err != nil {
			return nil, err
		}
		if saved.Channel == "" {
			return nil, errors.New("the Slack app needs the channel")
		}
		config := *saved
		config.APIURL = settings.APIURL
		m.saved = &savedApp{config: config, channel: SlackChannel{ID: config.Channel}}
	}
	return m, nil
}

// Run starts the app of the settings and keeps the apps until ctx ends. Then it stops them.
func (m *SlackControl) Run(ctx context.Context) {
	m.mu.Lock()
	m.ctx = ctx
	saved := m.saved
	var live *runningApp
	if saved != nil {
		live = m.start(saved.config, "")
		m.setLive(live)
	}
	m.mu.Unlock()
	if saved != nil {
		m.describe(ctx, saved, live.slack)
	}
	<-ctx.Done()
	m.mu.Lock()
	apps := append([]*runningApp{m.live}, m.ending...)
	if m.draft != nil {
		apps = append(apps, m.draft.trial)
	}
	m.mu.Unlock()
	for _, app := range apps {
		app.stop()
	}
}

// start runs an app. team is the ID of its workspace, or "" when the app asks Slack. The
// caller holds m.mu, and Run has started.
func (m *SlackControl) start(config SlackConfig, team string) *runningApp {
	slack := newSlack(m.service, config, m.conns)
	slack.notice = m.noticed
	slack.setTeam(team)
	if m.tune != nil {
		m.tune(slack.socket)
	}
	ctx, cancel := context.WithCancel(m.ctx)
	app := &runningApp{slack: slack, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(app.done)
		slack.Run(ctx)
	}()
	return app
}

// setLive makes app the app that posts and gets the clicks, and returns the one before,
// which the caller stops after it lets go of m.mu. The caller holds m.mu.
func (m *SlackControl) setLive(app *runningApp) *runningApp {
	old := m.live
	if old != nil {
		m.service.unregister(old.slack)
	}
	m.live = app
	if app != nil {
		m.service.register(app.slack)
		m.stopped = ""
	}
	return old
}

// describe reads the workspace and the name of the channel of the saved app for the status,
// with the app that runs. When Slack refuses the bot token for good, the app tells its owner,
// as at run time: the saved app moves to Disconnected. Another failure only leaves them out.
func (m *SlackControl) describe(ctx context.Context, saved *savedApp, client *Slack) {
	identity, err := client.identity(ctx)
	if err != nil {
		slog.Warn("slack: the workspace of the app is not known", "error", err)
		return
	}
	channel, err := client.conversation(ctx, saved.config.Channel)
	if err != nil {
		slog.Warn("slack: the channel of the app is not known", "error", err)
		channel = saved.channel
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saved == saved {
		m.saved = &savedApp{config: saved.config, identity: identity, channel: channel,
			revoked: saved.revoked}
	}
}

// running returns the app that runs, or nil.
func (m *SlackControl) running() *Slack {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live == nil {
		return nil
	}
	return m.live.slack
}

// Channel implements notify.Adapter.
func (*SlackControl) Channel() string { return "slack" }

// Targets implements notify.Adapter.
func (m *SlackControl) Targets(audience string) []string {
	if app := m.running(); app != nil {
		return app.Targets(audience)
	}
	if m.Webhook != nil {
		return m.Webhook.Targets(audience)
	}
	return nil
}

// Send implements notify.Adapter: with the app while it runs, else with the webhook.
func (m *SlackControl) Send(ctx context.Context, audience string, msg notify.Message) error {
	if app := m.running(); app != nil {
		return app.Send(ctx, audience, msg)
	}
	if m.Webhook != nil {
		return m.Webhook.Send(ctx, audience, msg)
	}
	return notify.ErrNotConfigured
}

func newID() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw) // crypto/rand.Read does not fail
	return hex.EncodeToString(raw)
}
