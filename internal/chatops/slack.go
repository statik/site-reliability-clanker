package chatops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/notify"
)

// The Slack adapter is a Slack app: it posts with the Web API and gets each click over a
// Socket Mode connection that it opens to Slack (socket.go). It was tested only against a
// fake Slack (package slacktest).
//
// Protocol, as the Slack documentation describes it:
//   - Click on a button (block_actions) and response_url:
//     https://docs.slack.dev/interactivity/handling-user-interaction
//   - https://docs.slack.dev/reference/methods/chat.postMessage and chat.update
//   - The answer 429 and Retry-After: https://docs.slack.dev/apis/web-api/rate-limits

const (
	slackApprove = "clanker_approve"
	slackReject  = "clanker_reject"
	// slackAsk is the button Ask of a request. Its value is the ID of the work item.
	slackAsk = "clanker_ask"
	// slackConfirm is the button of a test message. Its value is the ID of the test.
	slackConfirm = "clanker_confirm"

	// slackTries is how many times a call of the Web API is sent when Slack answers 429.
	// slackWaitCap is the longest wait that the app accepts from Retry-After: a call that
	// must wait longer fails at once.
	slackTries   = 3
	slackWaitCap = 30 * time.Second
)

// SlackConfig is the registration of the Slack app.
type SlackConfig struct {
	// BotToken (xoxb-) posts messages. AppToken (xapp-) is the app-level token with the
	// scope connections:write, which opens the Socket Mode connection. Both are secrets.
	BotToken string
	AppToken string
	// Channel is the ID or the name of the channel for the messages.
	Channel string
	// APIURL is the address of the Slack Web API. Empty selects the real one.
	APIURL string
}

// Slack is the adapter for Slack. It is a notify.Adapter for the channel "slack". Run
// keeps its Socket Mode connection, where the clicks come. SlackControl makes, starts and
// stops it.
type Slack struct {
	service *Service
	config  SlackConfig
	client  *http.Client
	socket  *socket
	// notice gets what the app tells its owner: a click on a test message, a revocation, a
	// stop or a long loss of the connection. For a click it returns the private answer to
	// the person. Nil drops each notice.
	notice func(*Slack, slackNotice) string
	// pace gives the posts of each channel their turn.
	pace *pacer

	// mu guards team and bot, the IDs of the workspace and of the bot user of the app once
	// they are known.
	mu   sync.Mutex
	team string
	bot  string
}

// checkSlackTokens refuses a token that is missing or of the wrong kind. The error never
// holds a token.
func checkSlackTokens(botToken, appToken string) error {
	if botToken == "" || appToken == "" {
		return errors.New("the Slack app needs the bot token and the app-level token")
	}
	if !strings.HasPrefix(botToken, "xoxb-") {
		return errors.New("the bot token of the Slack app must start with xoxb-: copy " +
			"the Bot User OAuth Token from OAuth & Permissions of the app")
	}
	if !strings.HasPrefix(appToken, "xapp-") {
		return errors.New("the app-level token of the Slack app must start with xapp-: " +
			"make one with the scope connections:write in Basic Information of the app")
	}
	return nil
}

// newSlack returns the adapter of a Slack app whose tokens checkSlackTokens accepted. It is
// not known to the shared part until the owner registers it.
func newSlack(service *Service, config SlackConfig, conns *connCount) *Slack {
	if config.APIURL == "" {
		config.APIURL = "https://slack.com/api"
	}
	s := &Slack{service: service, config: config, client: &http.Client{Timeout: 10 * time.Second},
		pace: newPacer(slackPostEvery)}
	s.socket = newSocket(s, conns)
	return s
}

// knownTeam returns the ID of the workspace of the app, or "" while it is not known.
func (s *Slack) knownTeam() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.team
}

// setTeam keeps the ID of the workspace of the app.
func (s *Slack) setTeam(team string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.team = team
}

// botUser returns the ID of the bot user of the app, and asks Slack (auth.test) when it is
// not known yet.
func (s *Slack) botUser(ctx context.Context) (string, error) {
	s.mu.Lock()
	bot := s.bot
	s.mu.Unlock()
	if bot != "" {
		return bot, nil
	}
	identity, err := s.identity(ctx)
	return identity.BotUser, err
}

// workspace returns the ID of the workspace of the app, and asks Slack (auth.test) when it
// is not known yet.
func (s *Slack) workspace(ctx context.Context) (string, error) {
	if team := s.knownTeam(); team != "" {
		return team, nil
	}
	identity, err := s.identity(ctx)
	if err != nil {
		return "", err
	}
	return identity.TeamID, nil
}

// tell gives a notice to the owner of the app.
func (s *Slack) tell(n slackNotice) {
	if s.notice != nil {
		s.notice(s, n)
	}
}

// Run keeps the Socket Mode connection of the app until ctx ends, or until Slack refuses
// the app-level token or turns Socket Mode off. Status says which.
func (s *Slack) Run(ctx context.Context) { s.socket.run(ctx) }

// Status returns the state of the Socket Mode connection.
func (s *Slack) Status() SocketStatus { return s.socket.Status() }

// Name implements Platform.
func (*Slack) Name() string { return "slack" }

// Channel implements notify.Adapter.
func (*Slack) Channel() string { return "slack" }

// Targets implements notify.Adapter.
func (s *Slack) Targets(string) []string {
	return []string{"Slack app in channel " + s.config.Channel}
}

// Send implements notify.Adapter. A request for approval gets the actions. Every other
// notification gets the title, the body, the facts and the link (slackNotification).
func (s *Slack) Send(ctx context.Context, _ string, m notify.Message) error {
	if m.Event == "approval.requested" && m.WorkItem != "" {
		return s.service.announce(ctx, s, m)
	}
	payload := slackNotification(m)
	payload["channel"] = s.config.Channel
	_, err := s.call(ctx, s.config.BotToken, "chat.postMessage", payload)
	return err
}

// slackAnswer is the part of an answer of chat.postMessage, chat.update and
// apps.connections.open that the adapter reads.
type slackAnswer struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	// URL is the address of a Socket Mode connection in the answer of apps.connections.open.
	URL string `json:"url"`
}

// slackHints say what to check after a refusal of Slack, by method.
var slackHints = map[string]string{
	"apps.connections.open": "Check the app-level token, its scope connections:write and that " +
		"Socket Mode is on for the app",
	"auth.test": "Check the bot token: copy the Bot User OAuth Token from OAuth & " +
		"Permissions of the app",
	"auth.revoke": "Remove the app in the settings of the workspace to end its tokens",
	"conversations.list": "Check that the app has the bot scopes channels:read and " +
		"groups:read, and install the app again after a change of its scopes",
	"conversations.info": "Check the channel ID, and that the app has the bot scopes " +
		"channels:read and groups:read",
	"conversations.join": "Check that the app has the bot scope channels:join",
	socketMethod: "Turn Socket Mode on in the settings of the app, then save the Slack " +
		"settings of S.R.C. again",
}

// slackError is a refusal of Slack: ok false and the reason in error.
type slackError struct {
	method, code string
}

func (e *slackError) Error() string {
	hint, found := slackHints[e.method]
	if !found {
		hint = "Check the bot token, the scope chat:write and that the app is a member of the " +
			"channel"
	}
	return fmt.Sprintf("Slack refused %s: %s. %s", e.method, e.code, hint)
}

// rateLimited is an answer 429 of Slack, with the wait that its header Retry-After asks for.
type rateLimited struct {
	method string
	wait   time.Duration
}

func (e *rateLimited) Error() string {
	return fmt.Sprintf("Slack limits the rate of %s and asks to wait %s", e.method, e.wait)
}

// slackRequest is one request of the Web API: the token, the method and the body with its
// content type.
type slackRequest struct {
	token, method, kind string
	body                []byte
}

// call runs one method of the Web API with a JSON body, as the methods that write take it.
// A post waits for its turn in its channel.
func (s *Slack) call(ctx context.Context, token, method string,
	payload map[string]any) (slackAnswer, error) {
	if channel, ok := payload["channel"].(string); ok && method == "chat.postMessage" {
		if err := s.pace.wait(ctx, channel); err != nil {
			return slackAnswer{}, fmt.Errorf("wait for the turn of a post in Slack: %w", err)
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return slackAnswer{}, fmt.Errorf("encode the Slack request %s: %w", method, err)
	}
	var answer slackAnswer
	err = s.send(ctx, slackRequest{token: token, method: method, body: body,
		kind: "application/json; charset=utf-8"}, &answer)
	return answer, err
}

// read runs one method of the Web API with form arguments, which every method takes, and
// decodes the answer into into. The methods that read, such as conversations.info, name
// only this content type in their reference.
func (s *Slack) read(ctx context.Context, token, method string, form url.Values,
	into any) error {
	return s.send(ctx, slackRequest{token: token, method: method, body: []byte(form.Encode()),
		kind: "application/x-www-form-urlencoded"}, into)
}

// send sends a request. Slack answers 200 also for a refusal, with ok false and the reason
// in error. On an answer 429 it waits as Retry-After asks and sends the request again,
// slackTries times at most.
func (s *Slack) send(ctx context.Context, request slackRequest, into any) error {
	for try := 1; ; try++ {
		err := s.post(ctx, request, into)
		var limited *rateLimited
		if !errors.As(err, &limited) {
			s.refused(request.token, err)
			return err
		}
		if err := waitAsAsked(ctx, limited, try); err != nil {
			return err
		}
	}
}

// refused tells the owner when Slack refuses the bot token for good: the token is revoked,
// or the workspace is gone. The app then stops.
func (s *Slack) refused(token string, err error) {
	if token == s.config.BotToken && stops(err) {
		s.tell(slackNotice{kind: noticeStopped, err: err})
	}
}

// waitAsAsked waits as an answer 429 asks before the next try, or says why the call stops:
// it was the last try, or the wait is longer than the cap or than the time of the call.
func waitAsAsked(ctx context.Context, limited *rateLimited, try int) error {
	switch {
	case try == slackTries:
		return fmt.Errorf("%w. It still did after %d tries", limited, try)
	case limited.wait > slackWaitCap:
		return fmt.Errorf("%w, longer than the %s that the app waits", limited, slackWaitCap)
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < limited.wait {
		return fmt.Errorf("%w, longer than the time left for the call", limited)
	}
	if !pause(ctx, limited.wait) {
		return ctx.Err()
	}
	return nil
}

// retryAfter reads the header Retry-After of an answer 429, in seconds. A header that is
// absent or not a number gives one second. A day is the most it gives, so that a huge
// number cannot overflow.
func retryAfter(header http.Header) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(header.Get("Retry-After")))
	if err != nil || seconds < 0 {
		return time.Second
	}
	return time.Duration(min(seconds, 24*60*60)) * time.Second
}

// post sends one request of the Web API and decodes an answer with ok true into into.
func (s *Slack) post(ctx context.Context, r slackRequest, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.config.APIURL+"/"+r.method,
		bytes.NewReader(r.body))
	if err != nil {
		return fmt.Errorf("build the Slack request %s: %w", r.method, err)
	}
	request.Header.Set("Content-Type", r.kind)
	request.Header.Set("Authorization", "Bearer "+r.token)
	response, err := s.client.Do(request)
	if err != nil {
		return fmt.Errorf("call Slack %s: %w", r.method, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusTooManyRequests {
		return &rateLimited{method: r.method, wait: retryAfter(response.Header)}
	}
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	var status struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return fmt.Errorf("Slack %s answered %d and no JSON", r.method, response.StatusCode)
	}
	if !status.OK {
		return &slackError{method: r.method, code: status.Error}
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("Slack %s answered JSON of another shape: %w", r.method, err)
	}
	return nil
}

// Post implements Platform.
func (s *Slack) Post(ctx context.Context, request Request) (Posted, error) {
	answer, err := s.call(ctx, s.config.BotToken, "chat.postMessage", map[string]any{
		"channel": s.config.Channel, "text": request.Title, "blocks": slackBlocks(request, "")})
	return Posted{Place: answer.Channel, Message: answer.TS}, err
}

// Close implements Platform.
func (s *Slack) Close(ctx context.Context, posted Posted, request Request, outcome string) error {
	_, err := s.call(ctx, s.config.BotToken, "chat.update", map[string]any{
		"channel": posted.Place, "ts": posted.Message, "text": request.Title + ": " + outcome,
		"blocks": slackBlocks(request, outcome)})
	return err
}

// slackClick is the part of a block_actions payload that the adapter reads.
type slackClick struct {
	Type string `json:"type"`
	User struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
	Team struct {
		ID     string `json:"id"`
		Domain string `json:"domain"`
	} `json:"team"`
	ResponseURL string `json:"response_url"`
	// Container is the message of the button that was clicked.
	Container struct {
		MessageTS string `json:"message_ts"`
		ChannelID string `json:"channel_id"`
	} `json:"container"`
	// TriggerID opens a modal for 3 seconds after the click.
	TriggerID string `json:"trigger_id"`
	Actions   []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
	// View is the modal of a view_submission.
	View slackView `json:"view"`
}

// account returns the account that clicked.
func (p slackClick) account() Account {
	name := p.User.Username
	if p.Team.Domain != "" {
		name += " in " + p.Team.Domain
	}
	return Account{Platform: "slack", Workspace: p.Team.ID, ID: p.User.ID, Name: name}
}

// click returns the decision that a payload asks for, or false when the payload is not a
// click on Approve or Reject. A click on the link button also comes here and asks nothing.
func (p slackClick) click() (Click, bool) {
	if p.Type != "block_actions" || len(p.Actions) != 1 {
		return Click{}, false
	}
	action := p.Actions[0]
	decision := map[string]string{slackApprove: "approve", slackReject: "reject"}[action.ActionID]
	workItem, binding, found := strings.Cut(action.Value, " ")
	if decision == "" || !found {
		return Click{}, false
	}
	return Click{Account: p.account(), WorkItem: workItem, Binding: binding,
		Decision: decision}, true
}

// test returns the ID of the test message whose Confirm the payload clicks, or false.
func (p slackClick) test() (string, bool) {
	if p.Type != "block_actions" || len(p.Actions) != 1 || p.Actions[0].ActionID != slackConfirm {
		return "", false
	}
	return p.Actions[0].Value, p.Actions[0].Value != ""
}

// asking returns the question that a click on Ask starts, with no text yet, and the message
// of the button, or false when the payload is not a click on Ask.
func (p slackClick) asking() (Question, Posted, bool) {
	if p.Type != "block_actions" || len(p.Actions) != 1 || p.Actions[0].ActionID != slackAsk ||
		p.Actions[0].Value == "" {
		return Question{}, Posted{}, false
	}
	return Question{Account: p.account(), WorkItem: p.Actions[0].Value, Via: viaForm},
		Posted{Place: p.Container.ChannelID, Message: p.Container.MessageTS}, true
}

// receive handles the payload of an envelope after its ack. A click on a button comes as an
// interactive payload of the type block_actions, and an event of the app as events_api. The
// ack starts the work of a submission of a form itself (ackPayload).
func (s *Slack) receive(ctx context.Context, kind string, payload json.RawMessage) {
	switch kind {
	case "interactive":
		s.interactive(ctx, payload)
	case "events_api":
		s.event(ctx, payload)
	}
}

// interactive handles a click, on Confirm of a test message, on Approve, on Reject or on
// Ask.
func (s *Slack) interactive(ctx context.Context, payload json.RawMessage) {
	var p slackClick
	if err := json.Unmarshal(payload, &p); err != nil {
		slog.Warn("slack: an interactive payload is not JSON; the app ignores it")
		return
	}
	if q, thread, ok := p.asking(); ok {
		s.askClicked(ctx, q, thread, p)
		return
	}
	if test, ok := p.test(); ok {
		s.confirmed(ctx, p, test)
		return
	}
	click, ok := p.click()
	switch {
	case !ok:
	case click.Decision == "reject":
		s.askReason(ctx, click, p)
	default:
		s.decide(ctx, click, p.ResponseURL)
	}
}

// confirmed tells the owner of a click on Confirm of a test message, and tells the person
// what the owner answers.
func (s *Slack) confirmed(ctx context.Context, p slackClick, test string) {
	if s.notice == nil {
		return
	}
	text := s.notice(s, slackNotice{kind: noticeTest, test: test, account: p.account()})
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := s.whisper(ctx, p.ResponseURL, Answer{Text: text}); err != nil {
		slog.Warn("slack: the private answer to the test was not sent", "error", err)
	}
}

// slackEvent is the part of an events_api payload that the app reads: the workspace, the
// type of the event, for tokens_revoked the users whose bot tokens Slack revoked, and for
// app_mention the message that mentions the app. The shapes:
// https://docs.slack.dev/reference/events/tokens_revoked,
// https://docs.slack.dev/reference/events/app_uninstalled and
// https://docs.slack.dev/reference/events/app_mention
type slackEvent struct {
	TeamID string `json:"team_id"`
	Event  struct {
		Type   string `json:"type"`
		Tokens struct {
			Bot []string `json:"bot"`
		} `json:"tokens"`
		User    string `json:"user"`
		Text    string `json:"text"`
		Channel string `json:"channel"`
		// ThreadTS is the timestamp of the first message of the thread of a reply.
		ThreadTS string `json:"thread_ts"`
	} `json:"event"`
}

// event handles an event of the app. A mention of the app is a question. When Slack
// revoked the bot token or uninstalled the app, the app stops.
func (s *Slack) event(ctx context.Context, payload json.RawMessage) {
	var p slackEvent
	if err := json.Unmarshal(payload, &p); err != nil {
		slog.Warn("slack: an events_api payload is not JSON; the app ignores it")
		return
	}
	switch {
	case p.Event.Type == "app_mention":
		s.mentioned(ctx, p)
	case p.Event.Type == "app_uninstalled":
		s.tell(slackNotice{kind: noticeStopped, err: errors.New("Slack says that the app " +
			"was uninstalled from the workspace (app_uninstalled)")})
	case p.Event.Type == "tokens_revoked" && len(p.Event.Tokens.Bot) > 0:
		s.tell(slackNotice{kind: noticeStopped, err: errors.New("Slack says that the bot " +
			"token was revoked (tokens_revoked)")})
	}
}

// decide runs a click on Approve and tells the person the result in a message that only
// that person sees.
func (s *Slack) decide(ctx context.Context, click Click, responseURL string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	answer, refused := s.refusal(ctx, click)
	if !refused {
		answer = s.service.Decide(ctx, click)
	}
	if err := s.whisper(ctx, responseURL, answer); err != nil {
		slog.Warn("chat approval: the private answer in Slack was not sent", "error", err)
	}
	if answer.Decided {
		s.after(ctx, click, answer)
	}
}

// The places of an account, as the app sees them.
const (
	// inWorkspace is an account of the workspace of the app.
	inWorkspace = iota
	// orgWide is an account of an install across an organization: the payload names no
	// workspace.
	orgWide
	// unchecked is an account whose workspace the app could not compare: Slack did not say
	// which workspace the app is in.
	unchecked
	// otherWorkspace is an account of another workspace.
	otherWorkspace
)

// placeOf compares the workspace of an account with the one of the app.
func (s *Slack) placeOf(ctx context.Context, a Account) int {
	if a.Workspace == "" || a.ID == "" {
		return orgWide
	}
	team, err := s.workspace(ctx)
	if err != nil {
		slog.Warn("slack: the workspace of the app is not known", "error", err)
		return unchecked
	}
	if a.Workspace != team {
		return otherWorkspace
	}
	return inWorkspace
}

// decisionOutside is the answer to a click of an account outside the workspace of the app.
var decisionOutside = map[int]string{
	orgWide: "This app is installed for a whole organization, which the control plane does " +
		"not support: the request names no workspace. Decide on the dashboard.",
	unchecked: "The control plane could not check with Slack which workspace the app is in. " +
		"Nothing was decided. Try again, or decide on the dashboard.",
	otherWorkspace: "This comes from another Slack workspace than the one of the app of " +
		"S.R.C. Nothing was decided.",
}

// refusal refuses an action that does not come from the workspace of the app: from an
// install across an organization, whose payload names no workspace, or from another
// workspace, which it records. Nothing is decided.
func (s *Slack) refusal(ctx context.Context, click Click) (Answer, bool) {
	switch place := s.placeOf(ctx, click.Account); place {
	case inWorkspace:
		return Answer{}, false
	case otherWorkspace:
		return s.service.refuse(click, "chatops", decisionOutside[place]), true
	default:
		return Answer{Text: decisionOutside[place], URL: s.service.workLink(click.WorkItem),
			URLTitle: "Open in S.R.C."}, true
	}
}

// after puts a decision that Slack recorded into the thread of the request, then closes the
// request. A change of a tier that chat decides needs one approval, so each decision in
// chat ends the request.
func (s *Slack) after(ctx context.Context, click Click, answer Answer) {
	posted, err := s.service.posted(ctx, "slack", click.WorkItem, click.Binding)
	if err == nil {
		err = s.reply(ctx, posted, threadText(click.Decision, answer.By, click.Comment))
	}
	if err != nil {
		slog.Warn("chat approval: the decision is not in the thread of the request in Slack",
			"work_item", click.WorkItem, "error", err)
	}
	s.service.Sweep(ctx)
}

// answerText is the text of an answer in mrkdwn, with its link.
func answerText(answer Answer) string {
	text := slackEscape(answer.Text)
	if answer.URL != "" {
		text += " <" + answer.URL + "|" + slackEscape(answer.URLTitle) + ">"
	}
	return text
}

// whisper sends the answer to the response_url of the click, as a message that only the
// person who clicked sees and that leaves the request in place. The address comes from the
// payload that Slack sent on the Socket Mode connection. It gets no token.
func (s *Slack) whisper(ctx context.Context, responseURL string, answer Answer) error {
	body, err := json.Marshal(map[string]any{"response_type": "ephemeral",
		"replace_original": false, "text": answerText(answer)})
	if err != nil {
		return fmt.Errorf("encode the answer: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, responseURL,
		bytes.NewReader(body))
	if err != nil {
		return errors.New("the response_url of the click is not a URL")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		// The error of the client holds the address, which works as a credential for a while.
		return errors.New("the request to the response_url failed")
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("the response_url answered %d", response.StatusCode)
	}
	return nil
}
