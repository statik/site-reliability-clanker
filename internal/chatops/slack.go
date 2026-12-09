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
// keeps its Socket Mode connection, where the clicks come.
type Slack struct {
	service *Service
	config  SlackConfig
	client  *http.Client
	socket  *socket
}

// NewSlack returns the adapter of a Slack app and makes it known to the shared part.
func NewSlack(service *Service, config SlackConfig) (*Slack, error) {
	if config.BotToken == "" || config.AppToken == "" || config.Channel == "" {
		return nil, errors.New("the Slack app needs the bot token, the app-level token and " +
			"the channel")
	}
	if !strings.HasPrefix(config.BotToken, "xoxb-") {
		return nil, errors.New("the bot token of the Slack app must start with xoxb-: copy " +
			"the Bot User OAuth Token from OAuth & Permissions of the app")
	}
	if !strings.HasPrefix(config.AppToken, "xapp-") {
		return nil, errors.New("the app-level token of the Slack app must start with xapp-: " +
			"make one with the scope connections:write in Basic Information of the app")
	}
	if config.APIURL == "" {
		config.APIURL = "https://slack.com/api"
	}
	s := &Slack{service: service, config: config, client: &http.Client{Timeout: 10 * time.Second}}
	s.socket = newSocket(s)
	service.register(s)
	return s, nil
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

// slackAnswer is the part of an answer of the Web API that the adapter reads.
type slackAnswer struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	// URL is the address of a Socket Mode connection in the answer of apps.connections.open.
	URL string `json:"url"`
}

// slackHints say what to check after a refusal of Slack, by method.
var slackHints = map[string]string{
	"apps.connections.open": "Check the app-level token, its scope connections:write and that " +
		"Socket Mode is on for the app",
	socketMethod: "Turn Socket Mode on in the settings of the app and restart the control plane",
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

// call runs one method of the Web API with a token. Slack answers 200 also for a refusal,
// with ok false and the reason in error. On an answer 429 it waits as Retry-After asks and
// sends the call again, slackTries times at most.
func (s *Slack) call(ctx context.Context, token, method string,
	payload map[string]any) (slackAnswer, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return slackAnswer{}, fmt.Errorf("encode the Slack request %s: %w", method, err)
	}
	for try := 1; ; try++ {
		answer, err := s.post(ctx, token, method, body)
		var limited *rateLimited
		if !errors.As(err, &limited) {
			return answer, err
		}
		if err := waitAsAsked(ctx, limited, try); err != nil {
			return answer, err
		}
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

// post sends one request of the Web API.
func (s *Slack) post(ctx context.Context, token, method string, body []byte) (slackAnswer,
	error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.config.APIURL+"/"+method,
		bytes.NewReader(body))
	if err != nil {
		return slackAnswer{}, fmt.Errorf("build the Slack request %s: %w", method, err)
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := s.client.Do(request)
	if err != nil {
		return slackAnswer{}, fmt.Errorf("call Slack %s: %w", method, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusTooManyRequests {
		return slackAnswer{}, &rateLimited{method: method, wait: retryAfter(response.Header)}
	}
	var answer slackAnswer
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err := json.Unmarshal(raw, &answer); err != nil {
		return slackAnswer{}, fmt.Errorf("Slack %s answered %d and no JSON", method,
			response.StatusCode)
	}
	if !answer.OK {
		return slackAnswer{}, &slackError{method: method, code: answer.Error}
	}
	return answer, nil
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
	name := p.User.Username
	if p.Team.Domain != "" {
		name += " in " + p.Team.Domain
	}
	return Click{Account: Account{Platform: "slack", Workspace: p.Team.ID, ID: p.User.ID,
		Name: name}, WorkItem: workItem, Binding: binding, Decision: decision}, true
}

// receive handles the payload of an envelope after its ack. A click on Approve or Reject
// comes as an interactive payload of the type block_actions. The app does not use the
// other envelopes yet.
func (s *Slack) receive(ctx context.Context, kind string, payload json.RawMessage) {
	if kind != "interactive" {
		return
	}
	var p slackClick
	if err := json.Unmarshal(payload, &p); err != nil {
		slog.Warn("slack: an interactive payload is not JSON; the app ignores it")
		return
	}
	if click, ok := p.click(); ok {
		s.decide(ctx, click, p.ResponseURL)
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
