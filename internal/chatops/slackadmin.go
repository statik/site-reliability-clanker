package chatops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
)

// The changes of the Slack settings. Only the admin role calls them (internal/api). The
// tokens never leave the control plane: no answer and no audit event holds one.

// settingsWait is how long a write of the settings may take. The write goes on when the
// person closes the page.
const settingsWait = 30 * time.Second

// SlackDraft is the answer of Check: what Slack says of the two tokens.
type SlackDraft struct {
	ID          string    `json:"draft"`
	Workspace   string    `json:"workspace"`
	WorkspaceID string    `json:"workspace_id"`
	App         string    `json:"app"`
	BotUser     string    `json:"bot_user"`
	BotName     string    `json:"bot_name"`
	Connections int       `json:"connections"`
	Expires     time.Time `json:"expires"`
	Warning     string    `json:"warning,omitempty"`
}

// Check asks Slack about two pasted tokens: the prefixes, then auth.test for the workspace
// and the bot user, then apps.connections.open and the hello of the app-level token. It
// refuses an install across an organization and two tokens of two apps. The tokens then
// stay in memory for draftLife under the ID of the draft, and nothing is written.
func (m *SlackControl) Check(ctx context.Context, botToken, appToken string) (SlackDraft,
	error) {
	botToken, appToken = strings.TrimSpace(botToken), strings.TrimSpace(appToken)
	if err := checkSlackTokens(botToken, appToken); err != nil {
		return SlackDraft{}, slackRefusal{kind: ErrSlackInput, err: err}
	}
	client := newSlack(m.service, SlackConfig{BotToken: botToken, AppToken: appToken,
		APIURL: m.apiURL}, nil)
	identity, greeting, err := inspect(ctx, client)
	if err != nil {
		return SlackDraft{}, err
	}
	draft := &slackDraft{id: newID(), config: client.config, identity: identity,
		connections: greeting.Connections, own: m.conns.count() + 1,
		expires: m.service.now().Add(draftLife)}
	draft.timer = time.AfterFunc(draftLife, func() { m.expire(draft) })
	m.mu.Lock()
	old := m.draft
	m.draft = draft
	m.mu.Unlock()
	old.end()
	return draft.view(), nil
}

// inspect asks Slack who the two tokens of an app are.
func inspect(ctx context.Context, client *Slack) (slackIdentity, greeting, error) {
	identity, err := client.identity(ctx)
	if err != nil {
		return slackIdentity{}, greeting{}, fromSlack(err)
	}
	if identity.OrgWide || identity.TeamID == "" {
		return slackIdentity{}, greeting{}, refusalOf(ErrSlackInput, "the app is installed "+
			"across an organization, which S.R.C. does not support: install it in one "+
			"workspace")
	}
	hello, err := client.probe(ctx)
	if err != nil {
		return slackIdentity{}, greeting{}, fromSlack(err)
	}
	if identity.App != "" && hello.Info.App != "" && identity.App != hello.Info.App {
		return slackIdentity{}, greeting{}, refusalOf(ErrSlackInput, "the bot token is of "+
			"the app %s and the app-level token of the app %s: copy both from the same app",
			identity.App, hello.Info.App)
	}
	return identity, hello, nil
}

func (d *slackDraft) view() SlackDraft {
	return SlackDraft{ID: d.id, Workspace: d.identity.Team, WorkspaceID: d.identity.TeamID,
		App: d.identity.App, BotUser: d.identity.BotUser, BotName: d.identity.BotName,
		Connections: d.connections, Expires: d.expires,
		Warning: connectionWarning(d.connections, d.own)}
}

// end stops the timer and the trial of a draft that is over. A nil draft does nothing.
func (d *slackDraft) end() {
	if d == nil {
		return
	}
	d.timer.Stop()
	d.trial.stop()
}

// expire forgets a draft at the end of its life.
func (m *SlackControl) expire(draft *slackDraft) {
	m.mu.Lock()
	current := m.draft == draft
	if current {
		m.draft = nil
	}
	m.mu.Unlock()
	if current {
		draft.end()
	}
}

// client returns an app that is not running with the tokens of a draft, or with those of the
// saved app for the draft "".
func (m *SlackControl) client(draftID string) (*Slack, slackIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if draftID != "" {
		if m.draft == nil || m.draft.id != draftID {
			return nil, slackIdentity{}, refusalOf(ErrSlackDraft, "the check of the tokens "+
				"is over: it lasts %s. Check the tokens again", draftLife)
		}
		return newSlack(m.service, m.draft.config, nil), m.draft.identity, nil
	}
	if m.saved == nil {
		return nil, slackIdentity{}, refusalOf(ErrSlackState, "Slack is not configured: "+
			"check the tokens first")
	}
	return newSlack(m.service, m.saved.config, nil), m.saved.identity, nil
}

// Channels lists the channels that the app of a draft, or the saved app for "", can see.
// more says that the workspace has more channels than the list.
func (m *SlackControl) Channels(ctx context.Context, draftID string) ([]SlackChannel, bool,
	error) {
	client, _, err := m.client(draftID)
	if err != nil {
		return nil, false, err
	}
	channels, more, err := client.channels(ctx)
	return channels, more, fromSlack(err)
}

// usableChannel reads a channel and refuses one that is archived or that is shared with
// another workspace or organization (Slack Connect).
func usableChannel(ctx context.Context, client *Slack, id string) (SlackChannel, error) {
	if !slackChannelID.MatchString(id) {
		return SlackChannel{}, refusalOf(ErrSlackInput, "%q is not the ID of a Slack "+
			"channel, such as C0123ABCD", id)
	}
	channel, err := client.conversation(ctx, id)
	if slackCode(err) == "channel_not_found" {
		return SlackChannel{}, refusalOf(ErrSlackInput, "the app sees no channel %s. For a "+
			"private channel, invite the app first", id)
	}
	if err != nil {
		return SlackChannel{}, fromSlack(err)
	}
	if channel.Shared {
		return SlackChannel{}, refusalOf(ErrSlackInput, "#%s is shared with another "+
			"workspace or organization (Slack Connect). The requests for approval must stay "+
			"in your workspace: choose another channel", channel.Name)
	}
	if channel.Archived {
		return SlackChannel{}, refusalOf(ErrSlackInput, "#%s is archived", channel.Name)
	}
	return channel, nil
}

// memberChannel is usableChannel for a channel where the app is a member.
func memberChannel(ctx context.Context, client *Slack, identity slackIdentity,
	id string) (SlackChannel, error) {
	channel, err := usableChannel(ctx, client, id)
	if err != nil || channel.Member {
		return channel, err
	}
	if channel.Private {
		return SlackChannel{}, refusalOf(ErrSlackInput, "the app is not a member of the "+
			"private channel #%s: type /invite @%s in the channel, then try again",
			channel.Name, identity.BotName)
	}
	return SlackChannel{}, refusalOf(ErrSlackInput, "the app is not a member of #%s: join "+
		"the channel first", channel.Name)
}

// Join makes the app of a draft, or the saved app for "", a member of a public channel.
func (m *SlackControl) Join(ctx context.Context, draftID, id string) (SlackChannel, error) {
	client, identity, err := m.client(draftID)
	if err != nil {
		return SlackChannel{}, err
	}
	channel, err := usableChannel(ctx, client, id)
	if err != nil || channel.Member {
		return channel, err
	}
	if channel.Private {
		return SlackChannel{}, refusalOf(ErrSlackInput, "an app cannot join the private "+
			"channel #%s: type /invite @%s in the channel", channel.Name, identity.BotName)
	}
	if err := client.join(ctx, id); err != nil {
		return SlackChannel{}, fromSlack(err)
	}
	channel.Member = true
	return channel, nil
}

// Test posts a test message with Confirm in a channel, with the app of a draft or the saved
// app for "". The app of a draft runs as a trial in that channel until the draft ends, so
// that the click comes. Status then shows the click.
func (m *SlackControl) Test(ctx context.Context, by orchestrator.User, draftID,
	id string) (SlackStatus, error) {
	client, identity, err := m.client(draftID)
	if err != nil {
		return SlackStatus{}, err
	}
	channel, err := memberChannel(ctx, client, identity, id)
	if err != nil {
		return SlackStatus{}, err
	}
	if draftID != "" {
		if err := m.runTrial(draftID, channel.ID); err != nil {
			return SlackStatus{}, err
		}
	}
	test := &slackTest{id: newID(), channel: channel, identity: identity, by: by,
		sentAt: m.service.now()}
	m.mu.Lock()
	m.test = test
	m.mu.Unlock()
	if err := client.postTest(ctx, channel.ID, test.id); err != nil {
		return SlackStatus{}, fromSlack(err)
	}
	return m.Status(), nil
}

// runTrial runs the app of a draft in a channel, unless it runs there already.
func (m *SlackControl) runTrial(draftID, channel string) error {
	m.mu.Lock()
	draft := m.draft
	switch {
	case m.ctx == nil:
		m.mu.Unlock()
		return refusalOf(ErrSlackState, "the control plane is still starting: try again")
	case draft == nil || draft.id != draftID:
		m.mu.Unlock()
		return refusalOf(ErrSlackDraft, "the check of the tokens is over: check them again")
	case draft.trial != nil && draft.trial.slack.config.Channel == channel:
		m.mu.Unlock()
		return nil
	}
	config := draft.config
	config.Channel = channel
	old := draft.trial
	draft.trial = m.start(config, draft.identity.TeamID)
	m.mu.Unlock()
	old.stop()
	return nil
}

// writable refuses a change when this control plane does not write its settings.
func (m *SlackControl) writable() error {
	if m.writer == nil {
		return refusalOf(ErrSlackState, "this control plane does not write its Slack "+
			"settings: it has no store for them, or its environment sets one of them, which "+
			"wins over the store at each start. Change %s, %s and %s where they are set, and "+
			"restart", ownsettings.SlackBotToken, ownsettings.SlackAppToken,
			ownsettings.SlackChannel)
	}
	return nil
}

// Save writes the tokens of a draft and the channel as the three settings, and turns the
// app on with them, in the place of the app before. The trial of the draft in that channel
// becomes the app, so its connection stays. Then it revokes the bot token of the app before
// when it is of another bot user (see retire).
func (m *SlackControl) Save(ctx context.Context, by orchestrator.User, draftID,
	id string) (SlackStatus, error) {
	m.changing.Lock()
	defer m.changing.Unlock()
	if err := m.writable(); err != nil {
		return SlackStatus{}, err
	}
	if draftID == "" {
		return SlackStatus{}, refusalOf(ErrSlackDraft, "Save needs a check of the tokens")
	}
	client, identity, err := m.client(draftID)
	if err != nil {
		return SlackStatus{}, err
	}
	channel, err := memberChannel(ctx, client, identity, id)
	if err != nil {
		return SlackStatus{}, err
	}
	config := client.config
	config.Channel = channel.ID
	m.mu.Lock()
	previous := m.saved
	started := m.ctx != nil
	m.mu.Unlock()
	if !started {
		return SlackStatus{}, refusalOf(ErrSlackState, "the control plane is still "+
			"starting: try again")
	}
	if err := m.write(ctx, config, previous); err != nil {
		return SlackStatus{}, err
	}
	saved := &savedApp{config: config, identity: identity, channel: channel}
	m.turnOn(draftID, saved)
	m.configured(by, saved, m.retire(ctx, by, previous, saved))
	return m.Status(), nil
}

// configured records chat.slack_configured. old says what became of the bot token of the
// app before, or is "" when there was none.
func (m *SlackControl) configured(by orchestrator.User, saved *savedApp, old string) {
	data := slackData(saved.identity, saved.channel)
	data["replaced"] = old != ""
	if old != "" {
		data["old_bot_token"] = old
	}
	m.record(audit.Event{Type: "chat.slack_configured", Actor: by.Name,
		Summary: fmt.Sprintf("%s set up the Slack app of %s in #%s", by.Display,
			saved.identity.Team, saved.channel.Name), Data: data})
}

// retire revokes the bot token of the app before a replace, and says what became of it, or
// "" when there was no app before. It keeps the token when the new app has the same one, or
// one of the same bot user: a revocation deactivates the bot user and removes it from its
// channels (the page of auth.revoke), so the new app would lose its bot user too.
func (m *SlackControl) retire(ctx context.Context, by orchestrator.User, previous,
	next *savedApp) string {
	switch {
	case previous == nil:
		return ""
	case previous.config.BotToken == next.config.BotToken:
		return "kept: the new app has the same bot token"
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settingsWait)
	defer cancel()
	before, err := m.identityOf(ctx, previous)
	switch {
	case stops(err):
		return "Slack had ended it already"
	case err != nil:
		return "not revoked: " + err.Error() + ". Remove the app before from the workspace " +
			"in Slack"
	case before.TeamID == next.identity.TeamID && before.BotUser == next.identity.BotUser:
		return "kept: it is a token of the same bot user, which a revocation would deactivate"
	}
	return m.revoke(ctx, by, previous)
}

// identityOf returns who the bot token of a saved app is: from the status, or else from
// Slack when the start could not read it.
func (m *SlackControl) identityOf(ctx context.Context, saved *savedApp) (slackIdentity, error) {
	if saved.identity.BotUser != "" {
		return saved.identity, nil
	}
	return newSlack(m.service, saved.config, nil).identity(ctx)
}

// turnOn makes saved the app of the settings and runs it: with the trial of the draft when
// it runs in the same channel, or else with a new connection.
func (m *SlackControl) turnOn(draftID string, saved *savedApp) {
	m.mu.Lock()
	draft := m.draft
	if draft != nil && draft.id == draftID {
		m.draft = nil
	} else {
		draft = nil
	}
	var next *runningApp
	if draft != nil && draft.trial != nil &&
		draft.trial.slack.config.Channel == saved.config.Channel {
		next, draft.trial = draft.trial, nil
	} else {
		next = m.start(saved.config, saved.identity.TeamID)
	}
	m.saved = saved
	old := m.setLive(next)
	m.mu.Unlock()
	draft.end()
	old.stop()
}

// write writes the three settings. When a write fails, it writes the settings before back,
// or clears them when there were none: a part of an app in the store would stop the next
// start of the control plane.
func (m *SlackControl) write(ctx context.Context, config SlackConfig, previous *savedApp) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settingsWait)
	defer cancel()
	for name, value := range settingValues(config) {
		if err := m.writer.Put(ctx, name, value); err != nil {
			m.restore(ctx, previous)
			return fmt.Errorf("write the Slack settings: %w. The settings before are back",
				err)
		}
	}
	return nil
}

func settingValues(config SlackConfig) map[string]string {
	return map[string]string{ownsettings.SlackBotToken: config.BotToken,
		ownsettings.SlackAppToken: config.AppToken, ownsettings.SlackChannel: config.Channel}
}

// restore writes the settings of previous back, or clears them for nil.
func (m *SlackControl) restore(ctx context.Context, previous *savedApp) {
	for _, name := range ownsettings.Names() {
		var err error
		if previous == nil {
			err = m.writer.Clear(ctx, name)
		} else {
			err = m.writer.Put(ctx, name, settingValues(previous.config)[name])
		}
		if err != nil {
			slog.Error("slack settings: a setting was not written back. Check the three "+
				"Slack settings in the store before the next start", "name", name, "error", err)
		}
	}
}

// ChangeChannel moves the saved app to another channel where it is a member.
func (m *SlackControl) ChangeChannel(ctx context.Context, by orchestrator.User,
	id string) (SlackStatus, error) {
	m.changing.Lock()
	defer m.changing.Unlock()
	if err := m.writable(); err != nil {
		return SlackStatus{}, err
	}
	client, identity, err := m.client("")
	if err != nil {
		return SlackStatus{}, err
	}
	channel, err := memberChannel(ctx, client, identity, id)
	if err != nil {
		return SlackStatus{}, err
	}
	m.mu.Lock()
	previous := m.saved
	m.mu.Unlock()
	config := previous.config
	config.Channel = channel.ID
	if err := m.write(ctx, config, previous); err != nil {
		return SlackStatus{}, err
	}
	m.turnOn("", &savedApp{config: config, identity: identity, channel: channel})
	data := slackData(identity, channel)
	data["from_channel"], data["from_channel_name"] = previous.channel.ID, previous.channel.Name
	m.record(audit.Event{Type: "chat.slack_channel_changed", Actor: by.Name,
		Summary: fmt.Sprintf("%s moved the Slack app of %s from #%s to #%s", by.Display,
			identity.Team, previous.channel.Name, channel.Name), Data: data})
	return m.Status(), nil
}

// SlackDisconnect is the answer of Disconnect.
type SlackDisconnect struct {
	Status SlackStatus `json:"status"`
	// Revoked says what became of the bot token.
	Revoked string `json:"revoked"`
	// AppToken says what to do with the app-level token, which no method revokes.
	AppToken string `json:"app_token"`
}

// slackAppTokenAdvice is the step that Disconnect leaves to the person. The page of
// auth.revoke names bot and user tokens, and no app-level token.
const slackAppTokenAdvice = "Slack documents no method that revokes an app-level token: " +
	"delete it in Basic Information of the app, or delete the app, at https://api.slack.com/apps"

// Disconnect turns Slack off: it stops the app, revokes the bot token with auth.revoke and
// clears the three settings. The notifications then go to the webhook, if there is one.
func (m *SlackControl) Disconnect(ctx context.Context, by orchestrator.User) (SlackDisconnect,
	error) {
	m.changing.Lock()
	defer m.changing.Unlock()
	if err := m.writable(); err != nil {
		return SlackDisconnect{}, err
	}
	m.mu.Lock()
	saved := m.saved
	old := m.setLive(nil)
	m.mu.Unlock()
	if saved == nil {
		return SlackDisconnect{}, refusalOf(ErrSlackState, "Slack is not configured")
	}
	old.stop()
	revoked := m.revoke(ctx, by, saved)
	if err := m.clear(ctx); err != nil {
		m.mu.Lock()
		m.stopped = err.Error()
		m.mu.Unlock()
		return SlackDisconnect{}, err
	}
	m.mu.Lock()
	m.saved, m.stopped, m.test = nil, "", nil
	m.mu.Unlock()
	data := slackData(saved.identity, saved.channel)
	data["revoked"] = revoked
	m.record(audit.Event{Type: "chat.slack_disconnected", Actor: by.Name,
		Summary: fmt.Sprintf("%s disconnected the Slack app of %s", by.Display,
			saved.identity.Team), Data: data})
	return SlackDisconnect{Status: m.Status(), Revoked: revoked,
		AppToken: slackAppTokenAdvice}, nil
}

// revoke revokes the bot token of the saved app once, and says what became of it.
func (m *SlackControl) revoke(ctx context.Context, by orchestrator.User,
	saved *savedApp) string {
	m.mu.Lock()
	done := saved.revoked
	m.mu.Unlock()
	if done {
		return "revoked before"
	}
	err := newSlack(m.service, saved.config, nil).revoke(ctx)
	switch {
	case err == nil:
		data := slackData(saved.identity, saved.channel)
		data["token"] = "bot"
		m.record(audit.Event{Type: "chat.slack_revoked", Actor: by.Name,
			Summary: fmt.Sprintf("%s revoked the bot token of the Slack app of %s", by.Display,
				saved.identity.Team), Data: data})
	case stops(err):
		slog.Info("slack: Slack had ended the bot token already", "error", err)
	default:
		return "not revoked: " + err.Error() + ". Remove the app from the workspace in Slack"
	}
	m.mu.Lock()
	saved.revoked = true
	m.mu.Unlock()
	if err != nil {
		return "Slack had ended it already"
	}
	return "revoked"
}

// clear clears the three settings.
func (m *SlackControl) clear(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settingsWait)
	defer cancel()
	failed := []error{}
	for _, name := range ownsettings.Names() {
		if err := m.writer.Clear(ctx, name); err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the Slack app is stopped, and its settings were not cleared: %w. "+
			"Disconnect again", errors.Join(failed...))
	}
	return nil
}
