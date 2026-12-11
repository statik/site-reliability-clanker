package chatops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// asking returns a world where alice is linked in Slack and the agent answers from the
// records, as in replay mode, with the timestamp of the request of WI-0001.
func asking(t *testing.T) (*world, string) {
	t.Helper()
	w := linkedSlack(t)
	w.service.Asker = &agent.Agent{DB: w.db, Audit: w.log, Orch: w.orch, Clock: fixedClock{},
		LLM: agent.Replay{}}
	_, ts := w.slack.request("WI-0001")
	return w, ts
}

// askPayload is a click of a person on Ask of the request with the timestamp ts.
func (f *fakeSlack) askPayload(person, id, ts string) map[string]any {
	payload := f.payload(person, slackAsk, id)
	payload["container"] = map[string]any{"type": "message", "message_ts": ts,
		"channel_id": slacktest.Channel, "is_ephemeral": false}
	return payload
}

// askForm clicks Ask of the request with the timestamp ts and returns the modal.
func askForm(t *testing.T, w *world, person, ts string) map[string]any {
	t.Helper()
	view, opened := w.slack.openForm(w.slack.askPayload(person, "WI-0001", ts))
	if !opened {
		t.Fatalf("Ask opened no modal: %q", w.slack.answers())
	}
	return view
}

// submitQuestion sends a submission of the modal of Ask with a question, and returns the
// ack of its envelope.
func (f *fakeSlack) submitQuestion(person string, view map[string]any,
	question string) slacktest.Ack {
	submission := map[string]any{"type": "view_submission",
		"user": map[string]any{"id": "U" + strings.ToUpper(person), "username": person},
		"team": map[string]any{"id": slacktest.Team, "domain": "acme"},
		"view": map[string]any{"id": "V0FAKE", "type": "modal",
			"callback_id": view["callback_id"], "private_metadata": view["private_metadata"],
			"state": map[string]any{"values": map[string]any{
				questionBlock: map[string]any{questionBlock: map[string]any{
					"type": "plain_text_input", "value": question}},
			}}}}
	id := f.deliver("interactive", submission)
	ack, _ := f.server.Acked(id)
	return ack
}

// mention sends a mention of the app by a person in the thread of ts, or in the channel
// when ts is empty, and waits for its ack.
func (f *fakeSlack) mention(person, ts, text string) {
	payload, _ := f.server.Mention("U"+strings.ToUpper(person), slacktest.Channel, ts, text)
	f.deliver("events_api", payload)
}

// reply returns the reply number n in the thread of ts as the app posted it, and the text
// that chat.update put in its place, or "".
func (f *fakeSlack) reply(ts string, n int) (string, string) {
	replies := []slacktest.Call{}
	for _, post := range f.server.Calls("chat.postMessage") {
		if post.Body["thread_ts"] == ts {
			replies = append(replies, post)
		}
	}
	if len(replies) <= n {
		return "", ""
	}
	posted, _ := replies[n].Body["text"].(string)
	answer := ""
	for _, update := range f.server.Calls("chat.update") {
		if update.Body["ts"] == replies[n].TS {
			answer, _ = update.Body["text"].(string)
		}
	}
	return posted, answer
}

// answered waits until the reply number n in the thread of ts has its answer.
func (f *fakeSlack) answered(ts string, n int) (string, string) {
	var posted, answer string
	waitFor(f.t, "the answer in the thread", func() bool {
		posted, answer = f.reply(ts, n)
		return answer != ""
	})
	return posted, answer
}

// ephemerals returns the bodies of the messages that only one person sees.
func (f *fakeSlack) ephemerals() []map[string]any {
	bodies := []map[string]any{}
	for _, call := range f.server.Calls("chat.postEphemeral") {
		bodies = append(bodies, call.Body)
	}
	return bodies
}

// hint sends a mention of alice and returns the message that only alice sees after it.
func (f *fakeSlack) hint(ts, text string) map[string]any {
	before := len(f.ephemerals())
	f.mention("alice", ts, text)
	waitFor(f.t, "the private answer", func() bool { return len(f.ephemerals()) > before })
	return f.ephemerals()[len(f.ephemerals())-1]
}

// answeredReplies counts the replies in the thread of ts that have their answer.
func (f *fakeSlack) answeredReplies(ts string) int {
	n := 0
	for i := 0; ; i++ {
		posted, answer := f.reply(ts, i)
		if posted == "" {
			return n
		}
		if answer != "" {
			n++
		}
	}
}

// runService runs the loop of the shared part until the test ends, and returns once the
// loop listens to the audit log: its first sweep closed a request that was over before the
// loop started.
func runService(t *testing.T, w *world) {
	t.Helper()
	w.workItem("WI-0009", "T2")
	w.announce(w.slack, "WI-0009")
	_, ts := w.slack.request("WI-0009")
	if _, err := w.db.Exec(`UPDATE work_items SET state = $1 WHERE id = 'WI-0009'`,
		orchestrator.StateRejected); err != nil {
		t.Fatal(err)
	}
	runLoop(t, w.service.Run)
	w.eventually("the first sweep", func() bool {
		for _, update := range w.slack.server.Calls("chat.update") {
			if update.Body["ts"] == ts {
				return true
			}
		}
		return false
	})
}

// checkAsked checks the one event chat.asked of a question of alice about WI-0001: it has
// the length of the question and the way, and neither the question nor the answer.
func checkAsked(t *testing.T, w *world, question, via string) {
	t.Helper()
	asked := w.events("chat.asked")
	if len(asked) != 1 {
		t.Fatalf("%d events chat.asked, want 1", len(asked))
	}
	e := asked[0]
	raw, _ := json.Marshal(e.Data)
	check(t, e.Actor == "alice" && e.WorkItem == "WI-0001", "the event: %+v", e)
	check(t, fmt.Sprint(e.Data["question_length"]) == fmt.Sprint(len(question)) &&
		e.Data["via"] == via, "the data: %s", raw)
	check(t, strings.Contains(string(raw), `"platform":"slack"`), "no origin: %s", raw)
	check(t, !strings.Contains(string(raw), question) && !strings.Contains(string(raw),
		"AwaitingApproval"), "the event holds the question or the answer: %s", raw)
}

func TestAskInSlackOpensAFormAndAnswersInTheThread(t *testing.T) {
	w, ts := asking(t)
	view := askForm(t, w, "alice", ts)
	raw, _ := json.Marshal(view)
	check(t, view["callback_id"] == slackAskView && view["private_metadata"] ==
		"WI-0001 "+slacktest.Channel+" "+ts, "the modal: %s", raw)
	check(t, has(string(raw), `"max_length":2000`, `"multiline":true`), "the modal: %s", raw)
	question := "Why does this need approval?"
	ack := w.slack.submitQuestion("alice", view, question)
	check(t, len(ack.Payload) == 0, "the ack of a question has a payload: %s", ack.Payload)
	posted, answer := w.slack.answered(ts, 0)
	lead := "*Alice Ng asked:* " + question + "\n"
	check(t, posted == lead+slackWorking, "the reply before the answer: %q", posted)
	check(t, strings.HasPrefix(answer, lead) && strings.Contains(answer,
		"WI-0001 Upgrade Paperboat is in state AwaitingApproval"), "the answer: %q", answer)
	checkAsked(t, w, question, viaForm)
	history, err := w.service.Asker.(*agent.Agent).History("WI-0001")
	check(t, err == nil && len(history) == 2 && history[0].Body == question &&
		history[0].User == "alice", "the Ask of the page of WI-0001: %+v", history)
}

func TestAMentionInTheThreadOfARequestIsAQuestionAboutItsWorkItem(t *testing.T) {
	w, ts := asking(t)
	w.workItem("WI-0002", "T2")
	w.click(w.slack, "alice", "WI-0001", "approve")
	w.eventually("the request closes", func() bool {
		for _, update := range w.slack.server.Calls("chat.update") {
			if update.Body["ts"] == ts {
				return elements(update.Body)[slackAsk] != nil
			}
		}
		return false
	})
	w.slack.mention("alice", ts, "Is anything waiting on me?")
	posted, answer := w.slack.answered(ts, 1)
	check(t, posted == slackWorking, "the reply before the answer: %q", posted)
	check(t, strings.HasPrefix(answer, "WI-0001 Upgrade Paperboat is in state") &&
		!strings.Contains(answer, "WI-0002"), "the answer: %q", answer)
	checkAsked(t, w, "Is anything waiting on me?", viaMention)
}

func TestAMentionOutsideTheThreadOfARequestGetsAHint(t *testing.T) {
	w, ts := asking(t)
	outside := w.slack.hint("", "What does this change do?")
	check(t, outside["text"] == askInThread && outside["user"] == "UALICE" &&
		outside["thread_ts"] == nil, "the hint in the channel: %v", outside)
	other := w.slack.hint("1700000000.999999", "And this one?")
	check(t, other["text"] == askInThread && other["thread_ts"] == "1700000000.999999",
		"the hint in another thread: %v", other)
	empty := w.slack.hint(ts, "  ")
	check(t, empty["text"] == askEmpty, "the answer to an empty question: %v", empty)
	w.slack.halt()
	check(t, len(w.slack.replies(ts)) == 0, "a reply in the thread: %q", w.slack.replies(ts))
	check(t, len(w.events("chat.asked")) == 0, "a question was asked")
}

func TestAnUnlinkedPersonWhoAsksGetsTheLink(t *testing.T) {
	w, ts := asking(t)
	if _, opened := w.slack.openForm(w.slack.askPayload("bob", "WI-0001", ts)); opened {
		t.Fatal("Ask of an account with no link opened the modal")
	}
	answer := w.slack.answers()[len(w.slack.answers())-1]
	check(t, has(answer, "S.R.C. answers the questions of a linked account only.",
		"Then ask again."), "the answer: %s", answer)
	w.slack.mention("bob", ts, "Why?")
	w.eventually("the private answer", func() bool { return len(w.slack.ephemerals()) == 1 })
	address := linkAddress.FindString(w.slack.ephemerals()[0]["text"].(string))
	if address == "" {
		t.Fatalf("no link address: %v", w.slack.ephemerals())
	}
	check(t, len(w.slack.replies(ts)) == 0, "an unlinked account got an answer")
	_, page := w.signedIn("bob@example.com").confirm(address)
	check(t, strings.Contains(page, "The account is linked"), "the link page: %s", page)
	w.slack.mention("bob", ts, "Why?")
	if _, answer := w.slack.answered(ts, 0); !strings.Contains(answer, "WI-0001") {
		t.Errorf("the answer after the link: %q", answer)
	}
}

// testClock is a clock that a test moves.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func TestAPersonCanAskTenQuestionsAnHour(t *testing.T) {
	w, ts := asking(t)
	clock := &testClock{at: time.Now()}
	w.service.now = clock.now
	for i := range AskLimit {
		w.slack.mention("alice", ts, fmt.Sprintf("Question %d?", i+1))
	}
	w.eventually("ten answers", func() bool { return w.slack.answeredReplies(ts) == AskLimit })
	over := w.slack.hint(ts, "One more?")
	check(t, over["text"] == "You asked 10 questions in the last hour, the most that S.R.C. "+
		"answers. Ask again in 60 minutes.", "the answer: %v", over)
	if _, opened := w.slack.openForm(w.slack.askPayload("alice", "WI-0001", ts)); opened {
		t.Error("Ask opened the modal over the limit")
	}
	clock.add(time.Hour)
	w.slack.mention("alice", ts, "And now?")
	w.eventually("the answer after the wait", func() bool {
		return w.slack.answeredReplies(ts) == AskLimit+1
	})
	check(t, len(w.events("chat.asked")) == AskLimit+1, "%d questions recorded",
		len(w.events("chat.asked")))
}

func TestTheLimitOfQuestionsCountsInTheWindow(t *testing.T) {
	var a asks
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for i := range 3 {
		check(t, a.take("alice", start.Add(time.Duration(i)*time.Minute), 3) == 0,
			"question %d was refused", i+1)
	}
	check(t, a.take("bob", start, 3) == 0, "the limit of alice stops bob")
	check(t, a.wait("alice", start.Add(3*time.Minute), 3) == 57*time.Minute,
		"the wait: %s", a.wait("alice", start.Add(3*time.Minute), 3))
	check(t, a.take("alice", start.Add(3*time.Minute), 3) == 57*time.Minute,
		"a fourth question was counted")
	check(t, a.wait("alice", start.Add(time.Hour), 3) == 0, "the first question still counts "+
		"after an hour")
	check(t, waitText(10, 30*time.Second) == "You asked 10 questions in the last hour, the "+
		"most that S.R.C. answers. Ask again in 1 minute.", "%q", waitText(10, 30*time.Second))
}

// fixedModel answers each request with the same text, as a live model does.
type fixedModel struct {
	answer string
	calls  atomic.Int64
}

func (*fixedModel) Mode() string { return "test" }

func (m *fixedModel) Complete(context.Context, agent.Request) (agent.Response, error) {
	m.calls.Add(1)
	return agent.Response{Message: agent.ChatMessage{Role: "assistant", Content: m.answer}}, nil
}

func TestALongAnswerIsCutWithALinkToThePage(t *testing.T) {
	w, ts := asking(t)
	model := &fixedModel{answer: strings.Repeat("Fish & chips. ", 400)}
	w.service.Asker = &agent.Agent{DB: w.db, Audit: w.log, Orch: w.orch, Clock: fixedClock{},
		LLM: model}
	w.slack.submitQuestion("alice", askForm(t, w, "alice", ts), "What does it do?")
	_, answer := w.slack.answered(ts, 0)
	link := "\n<" + w.url + "/work/WI-0001|Read the whole answer on the page of WI-0001>"
	check(t, utf8.RuneCountInString(answer) <= slackTextLimit, "the answer has %d characters",
		utf8.RuneCountInString(answer))
	check(t, strings.HasSuffix(answer, "..."+link), "the end of the answer: %q",
		answer[max(len(answer)-200, 0):])
	body := strings.TrimSuffix(strings.TrimSuffix(answer, link), "...")
	check(t, strings.HasSuffix(body, "&amp;") || !strings.Contains(body[len(body)-5:], "&"),
		"the cut leaves half of an escape: %q", body[len(body)-10:])
}

func TestTheDailyLimitStopsAnAnswerInSlack(t *testing.T) {
	w, ts := asking(t)
	model := &fixedModel{answer: "Never sent."}
	asker := &agent.Agent{DB: w.db, Audit: w.log, Orch: w.orch, Clock: fixedClock{},
		LLM: model, DailyBudgetUSD: 1}
	if _, err := w.db.Exec(`INSERT INTO agent_calls (role, work_item, model, mode,
		prompt_tokens, completion_tokens, cost_usd, transcript, at)
		VALUES ('explainer', 'WI-0001', 'm', 'test', 1, 1, 1.5, '{}', $1)`,
		store.FormatTime(fixedClock{}.Now())); err != nil {
		t.Fatal(err)
	}
	w.service.Asker = asker
	w.slack.mention("alice", ts, "What does it do?")
	_, answer := w.slack.answered(ts, 0)
	check(t, answer == "S.R.C. cannot answer now: the inference budget of 1.00 USD for "+
		"today is spent. Ask again tomorrow.", "the answer: %q", answer)
	check(t, model.calls.Load() == 0, "the model got %d requests over the limit",
		model.calls.Load())
}

func TestTheQuestionAndTheAnswerInTheThreadAreScrubbed(t *testing.T) {
	w, ts := asking(t)
	if _, err := w.db.Exec(`UPDATE work_items SET title = 'Rotate password=frame-t-9917'
		WHERE id = 'WI-0001'`); err != nil {
		t.Fatal(err)
	}
	w.slack.submitQuestion("alice", askForm(t, w, "alice", ts),
		"Does it log in with password=frame-q-7731 <here>?")
	posted, answer := w.slack.answered(ts, 0)
	check(t, strings.Contains(answer, "Rotate"), "the answer has no records: %q", answer)
	check(t, !strings.Contains(posted+answer, "frame-q-7731") &&
		!strings.Contains(answer, "frame-t-9917"), "a secret is in the thread: %q", answer)
	check(t, strings.Contains(posted, "&lt;here&gt;"), "the question is not escaped: %q", posted)
}

func TestTheFormOfAskRefusesWhatItCannotAnswer(t *testing.T) {
	w, ts := asking(t)
	view := askForm(t, w, "alice", ts)
	broken := map[string]any{"callback_id": slackAskView, "private_metadata": "WI-0001"}
	for _, c := range []struct {
		view     map[string]any
		question string
		want     string
	}{
		{view, "   ", "Write the question."},
		{view, strings.Repeat("q", questionLimit+1), askTooLong},
		{broken, "Why?", "This form names no request."},
	} {
		ack := w.slack.submitQuestion("alice", c.view, c.question)
		check(t, has(string(ack.Payload), `"response_action":"errors"`, c.want),
			"the ack: %s", ack.Payload)
	}
	w.slack.halt()
	check(t, len(w.slack.replies(ts)) == 0, "a refused form got an answer")
	check(t, len(w.events("chat.asked")) == 0, "a refused form was recorded as a question")
}

func TestAQuestionFromAnotherWorkspaceIsRefusedAndRecorded(t *testing.T) {
	w, ts := asking(t)
	view := askForm(t, w, "alice", ts)
	if _, opened := w.slack.openForm(foreign(w.slack.askPayload("alice", "WI-0001",
		ts))); opened {
		t.Error("Ask from another workspace opened the modal")
	}
	question := map[string]any{questionBlock: map[string]any{questionBlock: map[string]any{
		"value": "Why?"}}}
	payload := map[string]any{"type": "view_submission",
		"user": map[string]any{"id": "UALICE", "username": "alice"},
		"team": map[string]any{"id": "T0OTHER"},
		"view": map[string]any{"callback_id": slackAskView,
			"private_metadata": view["private_metadata"],
			"state":            map[string]any{"values": question}}}
	id := w.slack.deliver("interactive", payload)
	ack, _ := w.slack.server.Acked(id)
	check(t, has(string(ack.Payload), "another Slack workspace"), "the ack: %s", ack.Payload)
	w.slack.halt()
	refused := w.events("chat.refused")
	check(t, len(refused) == 2 && refused[1].Actor == "chatops" &&
		refused[1].Data["via"] == viaForm, "the refusals: %+v", refused)
	check(t, len(w.slack.replies(ts)) == 0, "a question from another workspace got an answer")
}

func TestAPersonWithNoRoleCannotAsk(t *testing.T) {
	w, ts := asking(t)
	if _, err := w.db.Exec(`DELETE FROM users WHERE name = 'alice'`); err != nil {
		t.Fatal(err)
	}
	w.slack.mention("alice", ts, "Why?")
	w.eventually("the private answer", func() bool { return len(w.slack.ephemerals()) == 1 })
	text, _ := w.slack.ephemerals()[0]["text"].(string)
	check(t, strings.Contains(text, "alice@example.com has no role"), "the answer: %s", text)
	refused := w.events("chat.refused")
	check(t, len(refused) == 1 && refused[0].Data["via"] == viaMention, "the refusals: %+v",
		refused)
}

func TestAskOnAnotherMessageOrWithNoModalIsRefused(t *testing.T) {
	w, ts := asking(t)
	if _, opened := w.slack.openForm(w.slack.askPayload("alice", "WI-0001",
		"1700000000.999999")); opened {
		t.Error("Ask of a message that is no request opened the modal")
	}
	check(t, w.slack.answers()[len(w.slack.answers())-1] == askInThread, "the answer: %q",
		w.slack.answers())
	if _, opened := w.slack.openForm(w.slack.askPayload("alice", "WI-0002", ts)); opened {
		t.Error("Ask that names another work item than the request opened the modal")
	}
	check(t, w.slack.answers()[len(w.slack.answers())-1] == askInThread, "the answer: %q",
		w.slack.answers())
	// A click with no trigger_id: views.open answers invalid_trigger_id.
	before := len(w.slack.answers())
	w.slack.deliver("interactive", w.slack.askPayload("alice", "WI-0001", ts))
	w.eventually("the answer", func() bool { return len(w.slack.answers()) > before })
	check(t, has(w.slack.answers()[before], "Slack did not open the form for the question"),
		"the answer: %q", w.slack.answers()[before])
}

func TestADecisionOutsideSlackGoesIntoTheThread(t *testing.T) {
	w, ts := asking(t)
	runService(t, w)
	w.workItem("WI-0002", "T2")
	w.announce(w.slack, "WI-0002")
	_, second := w.slack.request("WI-0002")
	ctx := context.Background()
	if _, err := w.orch.Decide(ctx, "WI-0001", orchestrator.Decision{User: "bob",
		Decision: "reject", Comment: "Not in the freeze."}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.orch.Decide(ctx, "WI-0002", orchestrator.Decision{User: "alice",
		Decision: "request_changes", Comment: "Pin the version.",
		Origin: map[string]string{"platform": orchestrator.MCPPlatform,
			"client": "claude-code"}}); err != nil {
		t.Fatal(err)
	}
	w.eventually("the replies", func() bool {
		return len(w.slack.replies(ts)) == 1 && len(w.slack.replies(second)) == 1
	})
	check(t, w.slack.replies(ts)[0] == "Rejected by Bob Okafor on the dashboard: Not in the "+
		"freeze.", "the reply: %q", w.slack.replies(ts))
	check(t, w.slack.replies(second)[0] == "Changes requested by Alice Ng through MCP with "+
		"claude-code: Pin the version.", "the reply: %q", w.slack.replies(second))
}

func TestADecisionInSlackOrTeamsGoesIntoTheThreadOnce(t *testing.T) {
	w, ts := asking(t)
	runService(t, w)
	w.workItem("WI-0002", "T2")
	w.announce(w.slack, "WI-0002")
	w.announce(w.teams, "WI-0002")
	_, second := w.slack.request("WI-0002")
	w.click(w.slack, "alice", "WI-0001", "approve")
	w.link(w.teams, "alice", "WI-0002")
	w.click(w.teams, "alice", "WI-0002", "approve")
	w.eventually("the reply of the decision in Teams", func() bool {
		return len(w.slack.replies(second)) == 1
	})
	check(t, w.slack.replies(second)[0] == "Approved by Alice Ng in Microsoft Teams.",
		"the reply: %q", w.slack.replies(second))
	check(t, len(w.slack.replies(ts)) == 1 && w.slack.replies(ts)[0] == "Approved by Alice Ng.",
		"the replies of the decision in Slack: %q", w.slack.replies(ts))
}

func TestTheOriginOfADecisionNamesWhereItWasMade(t *testing.T) {
	for _, c := range []struct {
		origin map[string]string
		want   string
		ok     bool
	}{
		{nil, " on the dashboard", true},
		{map[string]string{"platform": "slack"}, "", false},
		{map[string]string{"platform": "mcp", "client": "claude-code"},
			" through MCP with claude-code", true},
		{map[string]string{"platform": "teams"}, " in Microsoft Teams", true},
		{map[string]string{"platform": "pager"}, " in pager", true},
	} {
		data := map[string]any{}
		if c.origin != nil {
			data["origin"] = c.origin
		}
		where, ok := elsewhere(data)
		check(t, where == c.want && ok == c.ok, "%v: %q %v", c.origin, where, ok)
	}
}

func TestCutEscapedKeepsWholeEscapes(t *testing.T) {
	check(t, cutEscaped("short", 10) == "short", "a short text changed")
	check(t, cutEscaped("abcdef &amp; ghi", 11) == "abcdef ...", "%q",
		cutEscaped("abcdef &amp; ghi", 11))
	check(t, cutEscaped("ab &amp; cdefghij", 13) == "ab &amp; c...", "%q",
		cutEscaped("ab &amp; cdefghij", 13))
}
