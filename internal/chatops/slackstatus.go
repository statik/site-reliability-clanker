package chatops

import (
	"fmt"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

// The states of Slack in SlackStatus.
const (
	SlackNotConfigured = "not_configured"
	SlackConnecting    = string(SocketConnecting)
	SlackConnected     = string(SocketConnected)
	SlackDisconnected  = string(SocketDisconnected)
)

// SlackStatus is the state of Slack, which every signed-in person may read. It holds no
// token.
type SlackStatus struct {
	State       string `json:"state"`
	Workspace   string `json:"workspace,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	App         string `json:"app,omitempty"`
	BotUser     string `json:"bot_user,omitempty"`
	// BotName is the handle of the bot user, as /invite @<handle> names it.
	BotName     string `json:"bot_name,omitempty"`
	Channel     string `json:"channel,omitempty"`
	ChannelName string `json:"channel_name,omitempty"`
	// Since is when the connection opened with no break since.
	Since      *time.Time `json:"connected_since,omitempty"`
	Reconnects int        `json:"reconnects_24h"`
	LastError  string     `json:"last_error,omitempty"`
	// Warning says that Slack counts more connections of the app than the control plane
	// holds: another program has the app-level token.
	Warning string           `json:"warning,omitempty"`
	Test    *SlackTestStatus `json:"test,omitempty"`
	// Writable is false when this control plane cannot write its Slack settings.
	Writable bool `json:"writable"`
}

// SlackTestStatus is the newest test message and its click.
type SlackTestStatus struct {
	Channel   string     `json:"channel"`
	SentBy    string     `json:"sent_by"`
	SentAt    time.Time  `json:"sent_at"`
	ClickedBy string     `json:"clicked_by,omitempty"`
	ClickedAt *time.Time `json:"clicked_at,omitempty"`
	// Text says what came, as a person reads it.
	Text string `json:"text"`
}

// Status returns the state of Slack.
func (m *SlackControl) Status() SlackStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := SlackStatus{State: SlackNotConfigured, Writable: m.writer != nil,
		Test: m.test.status()}
	if m.saved == nil {
		return status
	}
	saved := m.saved
	status.Workspace, status.WorkspaceID = saved.identity.Team, saved.identity.TeamID
	status.App, status.BotUser = saved.identity.App, saved.identity.BotUser
	status.BotName = saved.identity.BotName
	status.Channel, status.ChannelName = saved.config.Channel, saved.channel.Name
	switch {
	case m.live != nil:
		socket := m.live.slack.Status()
		status.State, status.Reconnects = string(socket.State), socket.Reconnects
		status.LastError = socket.LastError
		if !socket.Since.IsZero() {
			status.Since = &socket.Since
		}
		status.Warning = connectionWarning(socket.Connections, socket.Own)
	case m.stopped != "":
		status.State, status.LastError = SlackDisconnected, m.stopped
	default:
		status.State = SlackConnecting
	}
	return status
}

// connectionWarning warns when Slack counts more connections of the app than the control
// plane holds.
func connectionWarning(connections, own int) string {
	if connections <= own {
		return ""
	}
	return fmt.Sprintf("Slack counts %d Socket Mode connections of this app, and this "+
		"control plane holds %d. Another program has the app-level token and can get the "+
		"clicks: make a new app-level token, delete the old one, and replace the tokens.",
		connections, own)
}

func (t *slackTest) status() *SlackTestStatus {
	if t == nil {
		return nil
	}
	status := &SlackTestStatus{Channel: t.channel.ID, SentBy: t.by.Display, SentAt: t.sentAt,
		Text: "Waiting for a click on Confirm in #" + t.channel.Name}
	if t.clicked != nil {
		status.ClickedBy, status.ClickedAt = t.clicked.Name, &t.clickedAt
		status.Text = "Click received from " + t.clicked.Name
	}
	return status
}

// noticeKind is the kind of a notice of an app to its owner.
type noticeKind int

const (
	// noticeTest is a click on Confirm of a test message.
	noticeTest noticeKind = iota + 1
	// noticeStopped says that Slack revoked a token, uninstalled the app or turned Socket
	// Mode off: the app cannot work any more.
	noticeStopped
	// noticeDown says that the connection is lost for socketDownLimit.
	noticeDown
)

// slackNotice is what an app tells its owner.
type slackNotice struct {
	kind noticeKind
	err  error
	// test and account are the test and the account of a click on Confirm.
	test    string
	account Account
	// since is when the connection was lost.
	since time.Time
}

// noticed handles a notice of an app, and returns the private answer to a click.
func (m *SlackControl) noticed(from *Slack, n slackNotice) string {
	switch n.kind {
	case noticeTest:
		return m.clicked(n)
	case noticeStopped:
		m.stoppedBySlack(from, n.err)
	case noticeDown:
		m.down(from, n)
	}
	return ""
}

// clicked records the first click on Confirm of the newest test.
func (m *SlackControl) clicked(n slackNotice) string {
	m.mu.Lock()
	test := m.test
	if test == nil || test.id != n.test {
		m.mu.Unlock()
		return "This test is over. Send a new test from the Slack settings of S.R.C."
	}
	if n.account.Workspace != test.identity.TeamID {
		m.mu.Unlock()
		return "This click comes from another workspace than the one of the app."
	}
	first := test.clicked == nil
	if first {
		account := n.account
		test.clicked, test.clickedAt = &account, m.service.now()
	}
	m.mu.Unlock()
	if first {
		data := slackData(test.identity, test.channel)
		data["clicked_by"], data["clicked_by_name"] = n.account.ID, n.account.Name
		m.record(audit.Event{Type: "chat.slack_tested", Actor: test.by.Name,
			Summary: fmt.Sprintf("%s tested the Slack app in #%s of %s: click received from %s",
				test.by.Display, test.channel.Name, test.identity.Team, n.account.Name),
			Data: data})
	}
	return "S.R.C. got your click on Confirm. The Slack app works in this channel."
}

// stoppedBySlack stops the app that Slack refused for good. The saved app moves to
// Disconnected, and the notifications go to the webhook again. The event is recorded under
// the lock, so that a status of Disconnected always has its event.
func (m *SlackControl) stoppedBySlack(from *Slack, reason error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	app, live := m.detach(from)
	if app != nil {
		// The notice can come from the connection of app, so nobody waits for it here.
		app.cancel()
		m.ending = append(m.ending, app)
	}
	if !live || m.saved == nil {
		return
	}
	m.stopped = reason.Error()
	data := slackData(m.saved.identity, m.saved.channel)
	data["reason"] = reason.Error()
	m.record(audit.Event{Type: "chat.slack_disconnected", Actor: "chatops",
		Summary: "The Slack app stopped: " + reason.Error(), Data: data})
}

// detach takes an app out of its place: the saved app that runs, or the trial of the draft.
// live says that it was the saved app. The caller holds m.mu.
func (m *SlackControl) detach(from *Slack) (app *runningApp, live bool) {
	if m.live != nil && m.live.slack == from {
		return m.setLive(nil), true
	}
	if m.draft != nil && m.draft.trial != nil && m.draft.trial.slack == from {
		app, m.draft.trial = m.draft.trial, nil
		return app, false
	}
	return nil, false
}

// down records that the connection of the saved app is lost for socketDownLimit.
func (m *SlackControl) down(from *Slack, n slackNotice) {
	m.mu.Lock()
	live := m.live != nil && m.live.slack == from
	saved := m.saved
	m.mu.Unlock()
	if !live || saved == nil {
		return
	}
	data := slackData(saved.identity, saved.channel)
	data["down_since"], data["error"] = n.since.UTC().Format(time.RFC3339), n.err.Error()
	m.record(audit.Event{Type: "chat.slack_connection_failed", Actor: "chatops",
		Summary: fmt.Sprintf("The Slack app has no Socket Mode connection since %s: %v",
			n.since.UTC().Format("15:04 UTC"), n.err), Data: data})
}

// slackData is the data of an audit event of the Slack settings: the workspace, the app and
// the channel. It never holds a token.
func slackData(identity slackIdentity, channel SlackChannel) map[string]any {
	return map[string]any{"workspace": identity.Team, "workspace_id": identity.TeamID,
		"app": identity.App, "channel": channel.ID, "channel_name": channel.Name}
}

// record appends an audit event of the Slack settings. As for the other changes of the
// settings, the control plane does not go on without the record.
func (m *SlackControl) record(e audit.Event) { m.service.audit.MustAppend(e) }
