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
	// Slack limits the text of a header block to 150 characters and of a section to 3000.
	slackHeaderLimit  = 150
	slackSectionLimit = 3000

	slackApprove = "clanker_approve"
	slackReject  = "clanker_reject"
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
	s := &Slack{service: service, config: config, client: &http.Client{Timeout: 10 * time.Second}}
	s.socket = newSocket(s, conns)
	return s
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
// notification is the message that the webhook sends, posted by the app.
func (s *Slack) Send(ctx context.Context, _ string, m notify.Message) error {
	if m.Event == "approval.requested" && m.WorkItem != "" {
		return s.service.announce(ctx, s, m)
	}
	payload := notify.Slack{}.Payload(m)
	payload["channel"] = s.config.Channel
	_, err := s.call(ctx, s.config.BotToken, "chat.postMessage", payload)
	return err
}

// slackEscape makes text safe for a mrkdwn field, where & < > have a meaning.
func slackEscape(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
}

func slackButton(text, actionID, style, value string) map[string]any {
	button := map[string]any{"type": "button", "action_id": actionID, "value": value,
		"text": map[string]any{"type": "plain_text", "text": text}}
	if style != "" {
		button["style"] = style
	}
	return button
}

func slackSection(text string) map[string]any {
	if len(text) > slackSectionLimit {
		text = text[:slackSectionLimit-3] + "..."
	}
	return map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}}
}

// slackBlocks draws a request. An open request has its actions. A closed one has the
// outcome in their place.
func slackBlocks(request Request, outcome string) []map[string]any {
	title := request.Title
	if len(title) > slackHeaderLimit {
		title = title[:slackHeaderLimit-3] + "..."
	}
	blocks := []map[string]any{{"type": "header",
		"text": map[string]any{"type": "plain_text", "text": title}}}
	if request.Sentence != "" {
		blocks = append(blocks, slackSection(slackEscape(request.Sentence)))
	}
	fields := []map[string]any{}
	for _, f := range request.Facts {
		fields = append(fields, map[string]any{"type": "mrkdwn",
			"text": fmt.Sprintf("*%s*\n%s", slackEscape(f[0]), slackEscape(f[1]))})
	}
	// A section holds at most ten fields.
	for start := 0; start < len(fields); start += 10 {
		blocks = append(blocks, map[string]any{"type": "section",
			"fields": fields[start:min(start+10, len(fields))]})
	}
	elements := []map[string]any{}
	switch {
	case outcome != "":
		blocks = append(blocks, slackSection("*"+slackEscape(outcome)+"*"))
	case request.Decide:
		value := request.WorkItem + " " + request.Binding
		elements = append(elements, slackButton("Approve", slackApprove, "primary", value),
			slackButton("Reject", slackReject, "danger", value))
	default:
		blocks = append(blocks, slackSection("Decide on the page that shows the whole plan. "+
			"A change of this tier cannot be decided here."))
	}
	open := slackButton("Open in S.R.C.", "clanker_open", "", request.WorkItem)
	open["url"] = request.Link
	return append(blocks, map[string]any{"type": "actions", "elements": append(elements, open)})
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
func (s *Slack) call(ctx context.Context, token, method string,
	payload map[string]any) (slackAnswer, error) {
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
	Actions     []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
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

// receive handles the payload of an envelope after its ack. A click on a button comes as an
// interactive payload of the type block_actions, and an event of the app as events_api.
func (s *Slack) receive(ctx context.Context, kind string, payload json.RawMessage) {
	switch kind {
	case "interactive":
		s.interactive(ctx, payload)
	case "events_api":
		s.event(payload)
	}
}

// interactive handles a click: on Confirm of a test message, or on Approve or Reject.
func (s *Slack) interactive(ctx context.Context, payload json.RawMessage) {
	var p slackClick
	if err := json.Unmarshal(payload, &p); err != nil {
		slog.Warn("slack: an interactive payload is not JSON; the app ignores it")
		return
	}
	if test, ok := p.test(); ok {
		s.confirmed(ctx, p, test)
		return
	}
	if click, ok := p.click(); ok {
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

// slackEvent is the part of an events_api payload that the app reads: the type of the event
// and, for tokens_revoked, the users whose bot tokens Slack revoked. The shapes:
// https://docs.slack.dev/reference/events/tokens_revoked and
// https://docs.slack.dev/reference/events/app_uninstalled
type slackEvent struct {
	Event struct {
		Type   string `json:"type"`
		Tokens struct {
			Bot []string `json:"bot"`
		} `json:"tokens"`
	} `json:"event"`
}

// event handles an event of the app. When Slack revoked the bot token or uninstalled the
// app, the app stops.
func (s *Slack) event(payload json.RawMessage) {
	var p slackEvent
	if err := json.Unmarshal(payload, &p); err != nil {
		slog.Warn("slack: an events_api payload is not JSON; the app ignores it")
		return
	}
	switch {
	case p.Event.Type == "app_uninstalled":
		s.tell(slackNotice{kind: noticeStopped, err: errors.New("Slack says that the app " +
			"was uninstalled from the workspace (app_uninstalled)")})
	case p.Event.Type == "tokens_revoked" && len(p.Event.Tokens.Bot) > 0:
		s.tell(slackNotice{kind: noticeStopped, err: errors.New("Slack says that the bot " +
			"token was revoked (tokens_revoked)")})
	}
}

// decide runs a click and tells the person the result in a message that only that person
// sees.
func (s *Slack) decide(ctx context.Context, click Click, responseURL string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	answer := Answer{Text: "This app is installed for a whole organization, which the control " +
		"plane does not support: the request names no workspace. Decide on the dashboard.",
		URL: s.service.workLink(click.WorkItem), URLTitle: "Open in S.R.C."}
	if click.Account.Workspace != "" && click.Account.ID != "" {
		answer = s.service.Decide(ctx, click)
	}
	if err := s.whisper(ctx, responseURL, answer); err != nil {
		slog.Warn("chat approval: the private answer in Slack was not sent", "error", err)
	}
	if answer.Decided {
		s.service.Sweep(ctx)
	}
}

// whisper sends the answer to the response_url of the click, as a message that only the
// person who clicked sees and that leaves the request in place. The address comes from the
// payload that Slack sent on the Socket Mode connection. It gets no token.
func (s *Slack) whisper(ctx context.Context, responseURL string, answer Answer) error {
	text := slackEscape(answer.Text)
	if answer.URL != "" {
		text += " <" + answer.URL + "|" + slackEscape(answer.URLTitle) + ">"
	}
	body, err := json.Marshal(map[string]any{"response_type": "ephemeral",
		"replace_original": false, "text": text})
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
