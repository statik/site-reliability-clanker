package chatops

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// proposal makes a work item the change of a proposal that author pushed on a branch, and
// returns the branch.
func (w *world) proposal(id, author string) string {
	w.t.Helper()
	branch := orchestrator.ProposalPrefix + author + "-paperboat"
	if _, err := w.orch.Forge.Commit(forge.CommitRequest{Repo: orchestrator.RunbooksRepo,
		Branch: branch, Base: "main", Author: author, Message: "Upgrade Paperboat",
		Files: map[string]string{"NOTE.md": "Upgrade\n"}}); err != nil {
		w.t.Fatal(err)
	}
	pr, err := w.orch.Forge.OpenPull(forge.PullRequest{Repo: orchestrator.RunbooksRepo,
		Title: "Upgrade Paperboat", Branch: branch, Author: author, WorkItem: id}, "then")
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE work_items SET pr_id = $1 WHERE id = $2`, pr.ID,
		id); err != nil {
		w.t.Fatal(err)
	}
	return branch
}

// request returns the newest request for approval of a work item that the app posted, with
// its ts. A reply in a thread is no request.
func (f *fakeSlack) request(id string) (map[string]any, string) {
	f.t.Helper()
	var message map[string]any
	ts := ""
	for _, post := range f.server.Calls("chat.postMessage") {
		_, reply := post.Body["thread_ts"]
		if !reply && slackButtons(post.Body)["clanker_open"] == id {
			message, ts = post.Body, post.TS
		}
	}
	if message == nil {
		f.t.Fatalf("the app posted no request for %s", id)
	}
	return message, ts
}

// replies returns the text of each post in the thread of a message.
func (f *fakeSlack) replies(ts string) []string {
	texts := []string{}
	for _, post := range f.server.Calls("chat.postMessage") {
		if post.Body["thread_ts"] == ts {
			text, _ := post.Body["text"].(string)
			texts = append(texts, text)
		}
	}
	return texts
}

// blocks returns the blocks of a message of one type.
func blocks(message map[string]any, kind string) []map[string]any {
	found := []map[string]any{}
	all, _ := message["blocks"].([]any)
	for _, b := range all {
		if block, _ := b.(map[string]any); block["type"] == kind {
			found = append(found, block)
		}
	}
	return found
}

// texts returns the text of each field of the sections of a message, or of each element of
// its context blocks.
func texts(message map[string]any, kind, key string) []string {
	found := []string{}
	for _, block := range blocks(message, kind) {
		items, _ := block[key].([]any)
		for _, item := range items {
			text, _ := item.(map[string]any)["text"].(string)
			found = append(found, text)
		}
	}
	return found
}

// elements returns the elements of the actions of a message, by action ID.
func elements(message map[string]any) map[string]map[string]any {
	found := map[string]map[string]any{}
	for _, block := range blocks(message, "actions") {
		items, _ := block["elements"].([]any)
		for _, item := range items {
			element, _ := item.(map[string]any)
			id, _ := element["action_id"].(string)
			found[id] = element
		}
	}
	return found
}

// textOf returns the text of a text object, such as the title of a dialog.
func textOf(value any) string {
	object, _ := value.(map[string]any)
	text, _ := object["text"].(string)
	return text
}

func TestASlackRequestShowsTheFactsOfThePageOfTheWorkItem(t *testing.T) {
	w := newWorld(t)
	w.workItem("WI-0001", "T2")
	names := []string{}
	for i := range 12 {
		names = append(names, fmt.Sprintf("terraform_data.old_%02d", i))
	}
	w.destroys("WI-0001", names...)
	branch := w.proposal("WI-0001", "bob")
	w.announce(w.slack, "WI-0001")
	message, _ := w.slack.request("WI-0001")

	fields := strings.Join(texts(message, "section", "fields"), "\n")
	for _, want := range []string{"*Environment*\nlocal", "*Layer*\n50-app", "*Tier*\nT2",
		"*Approvals*\n0 of 1", "*Proposed by*\nBob Okafor", "*Branch*\n" + branch,
		"*Destroys or replaces*\n12: destroy terraform_data.old_00 in 50-app; destroy " +
			"terraform_data.old_01 in 50-app;",
		"destroy terraform_data.old_09 in 50-app (2 more on the page of the work item)"} {
		check(t, strings.Contains(fields, want), "the fields have no %q: %s", want, fields)
	}
	check(t, !strings.Contains(fields, "old_10"), "the request names more than 10: %s", fields)

	binding, err := w.orch.Binding(mustGet(t, w, "WI-0001"))
	if err != nil {
		t.Fatal(err)
	}
	footer := texts(message, "context", "elements")
	check(t, len(footer) == 3 && footer[0] == "Commit `c0ffee`" &&
		footer[1] == "Binding `"+binding[:12]+"`" && strings.HasPrefix(footer[2], "Requested "),
		"the context: %q", footer)
	checkActions(t, w, elements(message))
}

// checkActions checks the buttons of a request of WI-0001 whose plans destroy 12
// resources: Approve has a dialog that names 10 of them at most, Reject has none, Ask names
// the work item.
func checkActions(t *testing.T, w *world, actions map[string]map[string]any) {
	t.Helper()
	check(t, len(actions) == 4 && actions[slackApprove] != nil && actions[slackReject] != nil &&
		actions[slackAsk]["value"] == "WI-0001" &&
		actions["clanker_open"]["url"] == w.url+"/work/WI-0001", "the actions: %v", actions)
	confirm, _ := actions[slackApprove]["confirm"].(map[string]any)
	text := textOf(confirm["text"])
	check(t, strings.HasPrefix(text, "The plans destroy or replace 12: destroy "+
		"terraform_data.old_00 in 50-app;") && strings.HasSuffix(text,
		"more on the page of the work item)"), "the dialog of Approve: %q", text)
	check(t, utf8.RuneCountInString(text) <= slackConfirmLimit, "the dialog has %d characters",
		utf8.RuneCountInString(text))
	check(t, confirm["style"] == "danger" && textOf(confirm["confirm"]) == "Approve" &&
		textOf(confirm["deny"]) == "Cancel" && textOf(confirm["title"]) == "Approve WI-0001?",
		"the dialog of Approve: %v", confirm)
	check(t, actions[slackReject]["confirm"] == nil, "Reject has a dialog: it opens a form")
}

func mustGet(t *testing.T, w *world, id string) orchestrator.WorkItem {
	t.Helper()
	wi, err := w.orch.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return wi
}

func TestTheDialogOfApproveSaysWhenNothingIsDestroyed(t *testing.T) {
	w := newWorld(t)
	w.workItem("WI-0001", "T2")
	w.announce(w.slack, "WI-0001")
	message, _ := w.slack.request("WI-0001")
	confirm, _ := elements(message)[slackApprove]["confirm"].(map[string]any)
	check(t, textOf(confirm["text"]) == "The plans destroy or replace nothing." &&
		confirm["style"] == "primary", "the dialog of Approve: %v", confirm)
	fields := strings.Join(texts(message, "section", "fields"), "\n")
	check(t, strings.Contains(fields, "*Destroys or replaces*\nNothing"), "fields: %s", fields)
	check(t, !strings.Contains(fields, "Proposed by"), "a change that nobody proposed: %s", fields)
}

func TestASlackRequestKeepsTheLimitsOfBlockKit(t *testing.T) {
	long := strings.Repeat("x", 2500)
	facts := [][2]string{}
	for i := range 12 {
		facts = append(facts, [2]string{fmt.Sprintf("Fact %d", i), long})
	}
	request := Request{WorkItem: "WI-0001", Binding: strings.Repeat("b", 64),
		Title: strings.Repeat("T", 200), Sentence: long + long, Facts: facts,
		Link: "https://clanker.example/work/WI-0001", Decide: true, DestroyCount: 3,
		Destroys: []string{strings.Repeat("d", 400), "destroy b", "destroy c"},
		Commit:   strings.Repeat("c", 40), At: "2026-12-10 12:00 UTC"}
	raw, err := json.Marshal(map[string]any{"blocks": slackBlocks(request, "")})
	if err != nil {
		t.Fatal(err)
	}
	var message map[string]any
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	header := blocks(message, "header")
	check(t, len(header) == 1 && utf8.RuneCountInString(textOf(header[0]["text"])) <= 150,
		"the header: %v", header)
	for _, section := range blocks(message, "section") {
		fields, _ := section["fields"].([]any)
		check(t, len(fields) <= slackFieldsLimit, "a section has %d fields", len(fields))
		check(t, utf8.RuneCountInString(textOf(section["text"])) <= slackSectionLimit,
			"a section text is too long")
	}
	for _, field := range texts(message, "section", "fields") {
		check(t, utf8.RuneCountInString(field) <= slackFieldLimit, "a field has %d characters",
			utf8.RuneCountInString(field))
	}
	confirm, _ := elements(message)[slackApprove]["confirm"].(map[string]any)
	text := textOf(confirm["text"])
	check(t, text == "The plans destroy or replace 3, named on the page of the work item",
		"a name that does not fit in the dialog: %q", text)
	footer := texts(message, "context", "elements")
	check(t, len(footer) == 3 && footer[0] == "Commit `cccccccccc`", "the context: %q", footer)
}

func TestATierT3RequestInSlackHasOnlyAskAndTheLink(t *testing.T) {
	w := newWorld(t)
	w.workItem("WI-0001", "T3")
	w.announce(w.slack, "WI-0001")
	message, _ := w.slack.request("WI-0001")
	actions := elements(message)
	check(t, len(actions) == 2 && actions[slackAsk] != nil && actions["clanker_open"] != nil,
		"the actions: %v", actions)
	fields := strings.Join(texts(message, "section", "fields"), "\n")
	check(t, strings.Contains(fields, "*Approvals*\n0 of 2"), "the fields: %s", fields)
	raw, _ := json.Marshal(message)
	check(t, strings.Contains(string(raw), "cannot be decided here"), "no note: %s", raw)
}

func TestRejectInSlackAsksForAReasonAndPostsItInTheThread(t *testing.T) {
	w := linkedSlack(t)
	_, ts := w.slack.request("WI-0001")
	view := rejectForm(t, w)
	raw, _ := json.Marshal(view)
	check(t, strings.Contains(string(raw), `"value":"request_changes"`), "the modal: %s", raw)
	answers := len(w.slack.answers())
	checkNoReasonRefused(t, w, view)

	ack := w.slack.submit("alice", view, "reject", "  Not in the freeze.  ")
	check(t, len(ack.Payload) == 0, "the ack of a valid form has a payload: %s", ack.Payload)
	w.eventually("the answer to the form", func() bool {
		return len(w.slack.answers()) > answers
	})
	approvals, err := w.orch.Approvals("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	check(t, len(approvals) == 1 && approvals[0].Decision == "reject" &&
		approvals[0].Comment == "Not in the freeze.", "the decisions: %+v", approvals)
	check(t, w.state("WI-0001") == orchestrator.StateRejected, "the state is %s",
		w.state("WI-0001"))
	ephemeral := w.slack.server.Calls("chat.postEphemeral")
	check(t, len(ephemeral) == 1 && ephemeral[0].Body["user"] == "UALICE" &&
		ephemeral[0].Body["channel"] == slacktest.Channel &&
		strings.Contains(w.slack.answers()[answers], "is recorded"),
		"the answer to the form: %v", ephemeral)
	w.eventually("the reply in the thread", func() bool { return len(w.slack.replies(ts)) == 1 })
	reply := w.slack.replies(ts)[0]
	check(t, reply == "Rejected by Alice Ng: Not in the freeze.", "the reply: %q", reply)
	w.eventually("the request closes", func() bool { return len(w.slack.closed()) == 1 })
	check(t, strings.Contains(w.slack.closed()[0], "Rejected by Alice Ng"), "closed: %s",
		w.slack.closed()[0])
}

// rejectForm clicks Reject on the request of WI-0001 as alice, and returns the modal that
// the app opened.
func rejectForm(t *testing.T, w *world) map[string]any {
	t.Helper()
	view, opened := w.slack.openForm(w.slack.clickPayload("alice", "WI-0001", "reject"))
	if !opened {
		t.Fatalf("Reject opened no modal: %q", w.slack.answers())
	}
	raw, _ := json.Marshal(view)
	check(t, view["callback_id"] == slackRejectView && view["type"] == "modal" &&
		utf8.RuneCountInString(textOf(view["title"])) <= slackModalTitle &&
		strings.Contains(string(raw), `"multiline":true`), "the modal: %s", raw)
	return view
}

// checkNoReasonRefused sends the form with no reason: its ack keeps the modal open with an
// error below the reason, and nothing is decided.
func checkNoReasonRefused(t *testing.T, w *world, view map[string]any) {
	t.Helper()
	ack := w.slack.submit("alice", view, "reject", "   ")
	var form map[string]any
	if err := json.Unmarshal(ack.Payload, &form); err != nil {
		t.Fatalf("the ack of a form with no reason has no payload: %q", ack.Payload)
	}
	errs, _ := form["errors"].(map[string]any)
	check(t, form["response_action"] == "errors" && errs[reasonBlock] != nil,
		"the ack of a form with no reason: %v", form)
	check(t, len(w.decisions("WI-0001")) == 0, "a form with no reason decided")
}

func TestTheFormOfRejectCanRequestChanges(t *testing.T) {
	w := linkedSlack(t)
	_, ts := w.slack.request("WI-0001")
	view := rejectForm(t, w)
	w.slack.submit("alice", view, "request_changes", "Pin the version.")
	w.eventually("the reply in the thread", func() bool { return len(w.slack.replies(ts)) == 1 })
	check(t, w.slack.replies(ts)[0] == "Changes requested by Alice Ng: Pin the version.",
		"the reply: %q", w.slack.replies(ts))
	check(t, w.state("WI-0001") == orchestrator.StateChangesRequested, "the state is %s",
		w.state("WI-0001"))
}

func TestTheFormOfRejectOfARunOffersOnlyReject(t *testing.T) {
	w := newWorld(t)
	w.workItem("WI-0001", "T2")
	if _, err := w.db.Exec(`UPDATE work_items SET kind = 'runbook:paperboat/restart'
		WHERE id = 'WI-0001'`); err != nil {
		t.Fatal(err)
	}
	w.announce(w.slack, "WI-0001")
	w.link(w.slack, "alice", "WI-0001")
	view := rejectForm(t, w)
	raw, _ := json.Marshal(view)
	check(t, strings.Contains(string(raw), `"value":"reject"`) &&
		!strings.Contains(string(raw), "request_changes"), "the modal of a run: %s", raw)
}

func TestRejectOpensNoFormForARequestThatIsOver(t *testing.T) {
	w := linkedSlack(t)
	payload := w.slack.clickPayload("alice", "WI-0001", "reject")
	w.plan("WI-0001", "second-plan")
	if _, opened := w.slack.openForm(payload); opened {
		t.Fatal("a click on Reject of an old plan opened the modal")
	}
	answer := w.slack.answers()[len(w.slack.answers())-1]
	check(t, has(answer, "The plan changed", "Nothing was decided"), "the answer: %s", answer)
	check(t, len(w.events("chat.refused")) == 1, "the refusal is not in the audit log")
	check(t, len(w.decisions("WI-0001")) == 0, "a click on an old plan decided")
}

func TestAFormThatSlackDidNotOpenDecidesNothing(t *testing.T) {
	w := linkedSlack(t)
	before := len(w.slack.answers())
	// A click with no trigger_id: views.open answers invalid_trigger_id.
	w.slack.deliver("interactive", w.slack.clickPayload("alice", "WI-0001", "reject"))
	w.eventually("the answer", func() bool { return len(w.slack.answers()) > before })
	answer := w.slack.answers()[before]
	check(t, has(answer, "Slack did not open the form", "Nothing was decided"), "answer: %s",
		answer)
	check(t, len(w.decisions("WI-0001")) == 0, "a click with no form decided")
}

func TestApproveInSlackPostsTheDecisionInTheThread(t *testing.T) {
	w := linkedSlack(t)
	_, ts := w.slack.request("WI-0001")
	answer := w.click(w.slack, "alice", "WI-0001", "approve")
	check(t, has(answer, "is recorded"), "the answer: %s", answer)
	w.eventually("the reply in the thread", func() bool { return len(w.slack.replies(ts)) == 1 })
	check(t, w.slack.replies(ts)[0] == "Approved by Alice Ng.", "the reply: %q",
		w.slack.replies(ts))
	w.eventually("the request closes", func() bool { return len(w.slack.closed()) == 1 })
}

func TestARefusedDecisionPostsNothingInTheThread(t *testing.T) {
	w := linkedSlack(t)
	_, ts := w.slack.request("WI-0001")
	w.plan("WI-0001", "second-plan")
	answer := w.click(w.slack, "alice", "WI-0001", "approve")
	check(t, has(answer, "plan of WI-0001 changed"), "the answer: %s", answer)
	w.slack.halt()
	check(t, len(w.slack.replies(ts)) == 0, "a refusal is in the thread: %q",
		w.slack.replies(ts))
}

// foreign moves a payload to another workspace than the one of the app.
func foreign(payload map[string]any) map[string]any {
	payload["team"] = map[string]any{"id": "T0OTHER", "domain": "other"}
	return payload
}

func TestSlackRefusesAClickFromAnotherWorkspace(t *testing.T) {
	w := linkedSlack(t)
	for _, decision := range []string{"approve", "reject"} {
		before := len(w.slack.answers())
		payload := foreign(w.slack.clickPayload("alice", "WI-0001", decision))
		if _, opened := w.slack.openForm(payload); opened {
			t.Fatalf("%s from another workspace opened the modal", decision)
		}
		w.eventually("the answer", func() bool { return len(w.slack.answers()) > before })
		answer := w.slack.answers()[before]
		check(t, has(answer, "another Slack workspace", "Nothing was decided"),
			"%s from another workspace: %s", decision, answer)
	}
	check(t, len(w.decisions("WI-0001")) == 0, "a click from another workspace decided")
	refused := w.events("chat.refused")
	check(t, len(refused) == 2 && refused[0].Actor == "chatops", "the refusals: %+v", refused)
}

func TestSlackRefusesAFormFromAnotherWorkspace(t *testing.T) {
	w := linkedSlack(t)
	view := rejectForm(t, w)
	submission := w.slack.submission("alice", view, "reject", "Not now.")
	submission["team"] = map[string]any{"id": "T0OTHER"}
	id := w.slack.deliver("interactive", submission)
	ack, _ := w.slack.server.Acked(id)
	var form map[string]any
	if err := json.Unmarshal(ack.Payload, &form); err != nil {
		t.Fatalf("the ack of a form from another workspace has no payload: %q", ack.Payload)
	}
	check(t, form["response_action"] == "errors", "the ack: %v", form)
	w.slack.halt()
	check(t, len(w.decisions("WI-0001")) == 0, "a form from another workspace decided")
	check(t, len(w.slack.server.Calls("chat.postEphemeral")) == 0, "it got an answer")
	refused := w.events("chat.refused")
	check(t, len(refused) == 1 && refused[0].Actor == "chatops" &&
		strings.Contains(refused[0].Summary, "another Slack workspace"),
		"the refusals of the form: %+v", refused)
}

func TestSlackPostsOneMessageASecondInAChannel(t *testing.T) {
	server, base := slacktest.Start(t, slackToken, slackAppToken)
	adapter := newSlack(New(nil, nil, nil, "https://clanker.example"), SlackConfig{
		BotToken: slackToken, AppToken: slackAppToken, Channel: slacktest.Channel,
		APIURL: base + "/api"}, nil)
	start := time.Now()
	for range 3 {
		if err := adapter.Send(t.Context(), "approvers", failure); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := adapter.call(t.Context(), slackToken, "chat.postMessage",
		map[string]any{"channel": slacktest.General, "text": "another channel"}); err != nil {
		t.Fatal(err)
	}
	posts := server.Calls("chat.postMessage")
	if len(posts) != 4 {
		t.Fatalf("%d posts, want 4", len(posts))
	}
	for i := 1; i < 3; i++ {
		// The fake records a post when it comes, so the gap can be a little short of the turn.
		gap := posts[i].At.Sub(posts[i-1].At)
		check(t, gap >= slackPostEvery-50*time.Millisecond, "post %d came %s after the one "+
			"before it in the channel", i+1, gap)
	}
	check(t, posts[3].At.Sub(posts[2].At) < 500*time.Millisecond,
		"the post in another channel waited %s", posts[3].At.Sub(posts[2].At))
	check(t, time.Since(start) < 3*slackPostEvery, "the posts took %s", time.Since(start))
}
