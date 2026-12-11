package chatops

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/notify"
)

const (
	slackToken    = "xoxb-test-token"
	slackAppToken = "xapp-test-token"
	teamsApp      = "11111111-2222-3333-4444-555555555555"
	teamsTenant   = "99999999-8888-7777-6666-555555555555"
	teamsSecret   = "test-app-secret"
	botToken      = "test-bot-token"
)

// fakeSlack is the fake Slack of package slacktest, with the Slack app connected to it
// over Socket Mode. A click goes to the app as an envelope on that connection.
type fakeSlack struct {
	t       *testing.T
	adapter *Slack
	server  *slacktest.Server
	// url is the base address of the fake.
	url string
	// halt stops the Socket Mode connection and waits for the work of each envelope.
	halt func()
}

// quick makes the times of the Socket Mode connection short, for a test.
func quick(k *socket) {
	k.retryBase = 10 * time.Millisecond
	k.helloWait = 2 * time.Second
	k.grace = 5 * time.Second
}

// newSlackApp returns a Slack app on its own fake Slack. Its Socket Mode connection does
// not run yet.
func newSlackApp(t *testing.T, service *Service) (*Slack, *slacktest.Server, string) {
	t.Helper()
	server, base := slacktest.Start(t, slackToken, slackAppToken)
	adapter := newSlack(service, SlackConfig{BotToken: slackToken, AppToken: slackAppToken,
		Channel: "#changes", APIURL: base + "/api"}, nil)
	service.register(adapter)
	quick(adapter.socket)
	// The tests post many messages in one channel. TestSlackPostsOneMessageASecondInAChannel
	// checks the pace of the app.
	adapter.pace = newPacer(time.Millisecond)
	return adapter, server, base
}

func newFakeSlack(t *testing.T, w *world) *fakeSlack {
	t.Helper()
	adapter, server, base := newSlackApp(t, w.service)
	return &fakeSlack{t: t, adapter: adapter, server: server, url: base,
		halt: runLoop(t, adapter.Run)}
}

func (f *fakeSlack) name() string { return "slack" }
func (f *fakeSlack) mark() string { return slackApprove }

func (f *fakeSlack) send(m notify.Message) error {
	return f.adapter.Send(context.Background(), "approvers", m)
}

// slackButtons returns the value of each button of a posted message, by action ID.
func slackButtons(message map[string]any) map[string]string {
	buttons := map[string]string{}
	blocks, _ := message["blocks"].([]any)
	for _, block := range blocks {
		elements, _ := block.(map[string]any)["elements"].([]any)
		for _, element := range elements {
			button, _ := element.(map[string]any)
			id, _ := button["action_id"].(string)
			buttons[id], _ = button["value"].(string)
		}
	}
	return buttons
}

// newest returns the buttons of the newest request for a work item.
func (f *fakeSlack) newest(id string) map[string]string {
	buttons := map[string]string{}
	for _, post := range f.server.Calls("chat.postMessage") {
		if found := slackButtons(post.Body); found["clanker_open"] == id {
			buttons = found
		}
	}
	return buttons
}

func (f *fakeSlack) offers(id string) bool { return f.newest(id)[slackApprove] != "" }

// slackPayload is the payload of a click on a button, as Slack sends it in an interactive
// envelope. base is the address of the fake, where the response_url is.
func slackPayload(base, person, actionID, value string) map[string]any {
	return map[string]any{"type": "block_actions",
		"user":         map[string]any{"id": "U" + strings.ToUpper(person), "username": person},
		"team":         map[string]any{"id": "T0ACME", "domain": "acme"},
		"response_url": base + slacktest.ResponsePath,
		"actions":      []map[string]any{{"type": "button", "action_id": actionID, "value": value}}}
}

func (f *fakeSlack) payload(person, actionID, value string) map[string]any {
	return slackPayload(f.url, person, actionID, value)
}

// clickPayload is the payload of a click on a decision of the newest request of a work
// item. A request with no such button gets a made-up value, as a forged click has.
func (f *fakeSlack) clickPayload(person, id, decision string) map[string]any {
	actionID := map[string]string{"approve": slackApprove, "reject": slackReject}[decision]
	value := f.newest(id)[actionID]
	if value == "" {
		value = id + " made-up-binding"
	}
	return f.payload(person, actionID, value)
}

// socket waits for the Socket Mode connection of the app and returns it.
func (f *fakeSlack) socket() *slacktest.Socket {
	var socket *slacktest.Socket
	waitFor(f.t, "the Socket Mode connection of the app", func() bool {
		socket = f.server.Newest()
		return socket != nil
	})
	return socket
}

// deliver sends an envelope to the app and waits for its ack. It returns the envelope_id.
// It reports a failure with Error, because a test can call it from another goroutine.
func (f *fakeSlack) deliver(kind string, payload any) string {
	id, err := f.socket().Send(kind, payload)
	if err != nil {
		f.t.Errorf("slack: send an envelope: %v", err)
		return ""
	}
	waitFor(f.t, "the ack of the envelope", func() bool {
		_, acked := f.server.Acked(id)
		return acked
	})
	return id
}

// fire clicks a decision. A click on Reject opens the modal for the reason, and fire sends
// the form with a reason, as the person does.
func (f *fakeSlack) fire(person, id, decision string) {
	payload := f.clickPayload(person, id, decision)
	if decision != "reject" {
		f.deliver("interactive", payload)
		return
	}
	if view, opened := f.openForm(payload); opened {
		f.submit(person, view, "reject", "Not this week.")
	}
}

// triggers counts the trigger_ids of the clicks on Reject and on Ask.
var triggers atomic.Int64

// openForm sends a click on Reject or on Ask with a new trigger_id, and returns the view
// that the app opened with that trigger_id. It returns false when the app answered the
// click in place of a view.
func (f *fakeSlack) openForm(payload map[string]any) (map[string]any, bool) {
	trigger := fmt.Sprintf("%d.%d.fake", time.Now().Unix(), triggers.Add(1))
	payload["trigger_id"] = trigger
	before := len(f.answers())
	f.deliver("interactive", payload)
	var view map[string]any
	waitFor(f.t, "a modal or an answer", func() bool {
		for _, call := range f.server.Calls("views.open") {
			if call.Body["trigger_id"] == trigger {
				view, _ = call.Body["view"].(map[string]any)
			}
		}
		return view != nil || len(f.answers()) > before
	})
	return view, view != nil
}

// submission is the payload of a submission of the modal of Reject: the person chose a
// decision and wrote a reason in the view that the app opened.
func (f *fakeSlack) submission(person string, view map[string]any, decision,
	reason string) map[string]any {
	return map[string]any{"type": "view_submission",
		"user": map[string]any{"id": "U" + strings.ToUpper(person), "username": person},
		"team": map[string]any{"id": slacktest.Team, "domain": "acme"},
		"view": map[string]any{"id": "V0FAKE", "type": "modal",
			"callback_id": view["callback_id"], "private_metadata": view["private_metadata"],
			"state": map[string]any{"values": map[string]any{
				choiceBlock: map[string]any{choiceBlock: map[string]any{"type": "radio_buttons",
					"selected_option": map[string]any{"value": decision}}},
				reasonBlock: map[string]any{reasonBlock: map[string]any{
					"type": "plain_text_input", "value": reason}},
			}}}}
}

// submit sends a submission of the modal and returns the ack of its envelope.
func (f *fakeSlack) submit(person string, view map[string]any, decision,
	reason string) slacktest.Ack {
	id := f.deliver("interactive", f.submission(person, view, decision, reason))
	ack, _ := f.server.Acked(id)
	return ack
}

// answers returns the texts that only the person sees: the answers on the response_url of
// a click and the ephemeral messages after a submission of a modal, in their order.
func (f *fakeSlack) answers() []string {
	texts := []string{}
	for _, call := range f.server.Calls("") {
		if call.Method == "response" || call.Method == "chat.postEphemeral" {
			text, _ := call.Body["text"].(string)
			texts = append(texts, text)
		}
	}
	return texts
}

func (f *fakeSlack) closed() []string {
	texts := []string{}
	for _, call := range f.server.Calls("chat.update") {
		texts = append(texts, call.Raw)
	}
	return texts
}

// fakeTeams is the token endpoint of Microsoft, the Bot Connector and its published keys,
// and it sends activities with tokens that are signed with the test key.
type fakeTeams struct {
	t       *testing.T
	w       *world
	adapter *Teams
	calls   calls
	url     string
	// key signs for Teams. otherChannelKey is published for another channel only.
	key             *rsa.PrivateKey
	otherChannelKey *rsa.PrivateKey
	posts           atomic.Int64
	cards           calls
}

func publishedKey(t *testing.T, key *rsa.PrivateKey, id, channel string) map[string]any {
	t.Helper()
	raw, err := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey, KeyID: id, Algorithm: "RS256",
		Use: "sig"})
	if err != nil {
		t.Fatal(err)
	}
	published := map[string]any{}
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatal(err)
	}
	published["endorsements"] = []string{channel}
	return published
}

func newFakeTeams(t *testing.T, w *world, site *http.ServeMux) *fakeTeams {
	t.Helper()
	f := &fakeTeams{t: t, w: w, key: testKey(t), otherChannelKey: testKey(t)}
	mux := http.NewServeMux()
	writeJSON := func(rw http.ResponseWriter, value any) {
		rw.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(rw).Encode(value); err != nil {
			t.Error(err)
		}
	}
	mux.HandleFunc("GET /meta", func(rw http.ResponseWriter, _ *http.Request) {
		writeJSON(rw, map[string]any{"issuer": connectorIssuer, "jwks_uri": f.url + "/keys"})
	})
	mux.HandleFunc("GET /keys", func(rw http.ResponseWriter, _ *http.Request) {
		writeJSON(rw, map[string]any{"keys": []any{publishedKey(t, f.key, "teams-key", "msteams"),
			publishedKey(t, f.otherChannelKey, "other-key", "webchat")}})
	})
	mux.HandleFunc("POST /token", func(rw http.ResponseWriter, r *http.Request) {
		want := url.Values{"grant_type": {"client_credentials"}, "client_id": {teamsApp},
			"client_secret": {teamsSecret}, "scope": {"https://api.botframework.com/.default"}}
		// The credentials are in the form and not in a header, as the documentation shows.
		_, _, basic := r.BasicAuth()
		if err := r.ParseForm(); err != nil || basic || r.PostForm.Encode() != want.Encode() {
			t.Errorf("the request for the token of the bot is not the documented form")
			http.Error(rw, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		writeJSON(rw, map[string]any{"token_type": "Bearer", "expires_in": 3600,
			"access_token": botToken})
	})
	connector := func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+botToken {
			http.Error(rw, "no token of the bot", http.StatusUnauthorized)
			return
		}
		f.calls.add(r)
		n := f.posts.Add(1)
		writeJSON(rw, map[string]any{"id": fmt.Sprintf("19:changes@thread.tacv2;messageid=%d", n),
			"activityId": strconv.FormatInt(n, 10)})
	}
	mux.HandleFunc("POST /v3/conversations", connector)
	mux.HandleFunc("PUT /v3/conversations/{conversation}/activities/{activity}", connector)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	f.url = server.URL
	adapter, err := NewTeams(w.service, TeamsConfig{AppID: teamsApp, AppSecret: teamsSecret,
		TenantID: teamsTenant, TokenURL: server.URL + "/token", MetadataURL: server.URL + "/meta"})
	if err != nil {
		t.Fatal(err)
	}
	f.adapter = adapter
	site.Handle(TeamsPath, adapter)
	// A person adds the app to a team. The bot learns its channel from this activity.
	added := f.activity("alice", "conversationUpdate")
	added["membersAdded"] = []map[string]any{{"id": "28:" + teamsApp}}
	if status, body := f.deliver(added, f.token(f.key, "teams-key", nil)); status != http.StatusOK {
		t.Fatalf("the activity that adds the bot answered %d: %s", status, body)
	}
	return f
}

func (f *fakeTeams) name() string { return "teams" }
func (f *fakeTeams) mark() string { return "Action.Execute" }

func (f *fakeTeams) send(m notify.Message) error {
	return f.adapter.Send(context.Background(), "approvers", m)
}

// token makes a token of the Bot Connector, signed with key. change edits the claims of a
// valid token.
func (f *fakeTeams) token(key *rsa.PrivateKey, keyID string, change func(map[string]any)) string {
	f.t.Helper()
	now := time.Now()
	claims := map[string]any{"iss": connectorIssuer, "aud": teamsApp, "serviceurl": f.url,
		"nbf": now.Add(-time.Minute).Unix(), "exp": now.Add(10 * time.Minute).Unix()}
	if change != nil {
		change(claims)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", keyID))
	if err != nil {
		f.t.Fatal(err)
	}
	raw, _ := json.Marshal(claims)
	signed, err := signer.Sign(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		f.t.Fatal(err)
	}
	return token
}

// activity is an activity from a person in the channel of the bot.
func (f *fakeTeams) activity(person, kind string) map[string]any {
	return map[string]any{"type": kind, "channelId": "msteams", "serviceUrl": f.url,
		"from": map[string]any{"id": "29:" + person, "name": person,
			"aadObjectId": "aad-" + person},
		"recipient":    map[string]any{"id": "28:" + teamsApp},
		"conversation": map[string]any{"id": "19:changes@thread.tacv2", "tenantId": teamsTenant},
		"channelData":  map[string]any{"tenant": map[string]any{"id": teamsTenant}}}
}

// deliver posts an activity to the messaging endpoint with a bearer token. An empty token
// sends no Authorization header.
func (f *fakeTeams) deliver(activity map[string]any, token string) (int, string) {
	raw, _ := json.Marshal(activity)
	request, err := http.NewRequest(http.MethodPost, f.w.url+TeamsPath, bytes.NewReader(raw))
	if err != nil {
		f.t.Error(err)
		return 0, ""
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		f.t.Error(err)
		return 0, ""
	}
	defer response.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(response.Body); err != nil {
		f.t.Error(err)
	}
	return response.StatusCode, body.String()
}

// cardData returns the data of each Action.Execute of a posted card, by verb.
func cardData(message map[string]any) map[string]any {
	data := map[string]any{}
	activity, _ := message["activity"].(map[string]any)
	attachments, _ := activity["attachments"].([]any)
	for _, attachment := range attachments {
		content, _ := attachment.(map[string]any)["content"].(map[string]any)
		actions, _ := content["actions"].([]any)
		for _, action := range actions {
			a, _ := action.(map[string]any)
			if verb, ok := a["verb"].(string); ok {
				data[verb] = a["data"]
			}
		}
	}
	return data
}

// newest returns the action data of the newest request for a work item.
func (f *fakeTeams) newest(id string) map[string]any {
	data := map[string]any{}
	for _, post := range f.calls.to("/v3/conversations") {
		if strings.Contains(post.text, "/work/"+id+`"`) {
			data = cardData(post.body)
		}
	}
	return data
}

func (f *fakeTeams) offers(id string) bool { return f.newest(id)["approve"] != nil }

// clickActivity is the invoke activity of a click on a decision of the newest request of a
// work item. A request with no such action gets made-up data, as a forged click has.
func (f *fakeTeams) clickActivity(person, id, decision string) map[string]any {
	data := f.newest(id)[decision]
	if data == nil {
		data = map[string]any{"work_item": id, "binding": "made-up-binding"}
	}
	invoke := f.activity(person, "invoke")
	invoke["name"] = "adaptiveCard/action"
	invoke["value"] = map[string]any{"trigger": "manual", "action": map[string]any{
		"type": "Action.Execute", "verb": decision, "data": data}}
	return invoke
}

func (f *fakeTeams) fire(person, id, decision string) {
	status, body := f.deliver(f.clickActivity(person, id, decision), f.token(f.key, "teams-key", nil))
	if status != http.StatusOK {
		f.t.Errorf("teams: a click with a valid token answered %d: %s", status, body)
		return
	}
	f.cards.mu.Lock()
	defer f.cards.mu.Unlock()
	f.cards.list = append(f.cards.list, recorded{text: body})
}

func (f *fakeTeams) answers() []string {
	f.cards.mu.Lock()
	defer f.cards.mu.Unlock()
	texts := []string{}
	for _, card := range f.cards.list {
		texts = append(texts, card.text)
	}
	return texts
}

func (f *fakeTeams) closed() []string {
	texts := []string{}
	for _, call := range f.calls.to("") {
		if call.method == http.MethodPut {
			texts = append(texts, call.text)
		}
	}
	return texts
}
