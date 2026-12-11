package chatops

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// Ask in Slack: a click on Ask of a request opens a modal with one question, as the modal of
// Reject opens. A mention of the app in the thread of a request is a question too. The
// answer goes into the thread of the request: "Working…" at once, then chat.update puts the
// answer in its place. A question that S.R.C. does not answer gets an answer that only the
// person sees.
//
// The Slack documentation (docs.slack.dev, read on 2026-12-10):
//   - https://docs.slack.dev/reference/events/app_mention: the event, its wrapper with
//     team_id, and the scope app_mentions:read
//   - https://docs.slack.dev/messaging/retrieving-messages: a reply in a thread has thread_ts,
//     the timestamp of the first message of the thread
//   - https://docs.slack.dev/reference/methods/chat.update: channel and ts name the message,
//     and its text has at most 4000 characters (msg_too_long)
//   - https://docs.slack.dev/reference/interaction-payloads/block_actions-payload: the
//     container of a click, with message_ts and channel_id
//
// Not confirmed in the documentation: that the event app_mention of a reply in a thread has
// thread_ts. The reference page of the event shows no reply.

const (
	// slackAskView is the callback_id of the modal of Ask, and questionBlock its input.
	slackAskView  = "clanker_ask"
	questionBlock = "question"
	// slackTextLimit is the most characters of the text of a message.
	slackTextLimit = 4000
	// slackEchoLimit is the most characters of a question that its reply in the thread
	// repeats.
	slackEchoLimit = 500
	slackWorking   = "_Working…_"
	// slackAskWait is the time of the checks of a question and of each call to Slack. The
	// answer of the agent has no limit here.
	slackAskWait = time.Minute
)

// The answers that refuse a question.
const (
	askInThread = "Ask in the thread of a request of S.R.C.: mention the app in a reply " +
		"there, or click Ask on the request."
	askEmpty   = "Write the question after the mention of the app."
	askTooLong = "Ask a shorter question: S.R.C. takes at most 2000 characters."
)

// questionOutside is the answer to a question of an account outside the workspace of the
// app.
var questionOutside = map[int]string{
	orgWide: "This app is installed for a whole organization, which the control plane does " +
		"not support: the question names no workspace. Ask on the page of the work item.",
	unchecked: "The control plane could not check with Slack which workspace the app is in. " +
		"Try again, or ask on the page of the work item.",
	otherWorkspace: "This comes from another Slack workspace than the one of the app of " +
		"S.R.C. S.R.C. does not answer it.",
}

// askView is the modal of Ask. Its private_metadata names the work item and the message of
// the request, whose thread gets the answer.
func askView(q Question, thread Posted) map[string]any {
	return map[string]any{"type": "modal", "callback_id": slackAskView,
		"title":            plainText(cut("Ask about "+q.WorkItem, slackModalTitle)),
		"submit":           plainText("Ask"),
		"close":            plainText("Cancel"),
		"private_metadata": q.WorkItem + " " + thread.Place + " " + thread.Message,
		"blocks": []map[string]any{
			slackSection("S.R.C. answers in the thread of the request, from the records of " +
				slackEscape(q.WorkItem) + ". Everybody in the channel reads the question and " +
				"the answer."),
			{"type": "input", "block_id": questionBlock, "label": plainText("Question"),
				"element": map[string]any{"type": "plain_text_input", "action_id": questionBlock,
					"multiline": true, "max_length": questionLimit}},
		}}
}

// askClicked opens the modal of a click on Ask when the checks of a question pass.
// Otherwise the person gets the answer.
func (s *Slack) askClicked(ctx context.Context, q Question, thread Posted, p slackClick) {
	ctx, cancel := context.WithTimeout(ctx, slackAskWait)
	defer cancel()
	_, answer, ok := s.questionChecks(ctx, q, thread)
	if ok {
		answer, ok = s.openAsk(ctx, q, thread, p.TriggerID)
	}
	if ok {
		return
	}
	if err := s.whisper(ctx, p.ResponseURL, answer); err != nil {
		slog.Warn("chat question: the private answer in Slack was not sent", "error", err)
	}
}

// openAsk opens the modal of Ask, or returns the answer when Slack did not open it.
func (s *Slack) openAsk(ctx context.Context, q Question, thread Posted, trigger string) (Answer,
	bool) {
	_, err := s.call(ctx, s.config.BotToken, "views.open", map[string]any{
		"trigger_id": trigger, "view": askView(q, thread)})
	if err != nil {
		slog.Warn("chat question: Slack did not open the modal of Ask", "error", err)
		return Answer{Text: "Slack did not open the form for the question. Click Ask again, " +
			"or ask on the page.", URL: s.service.workLink(q.WorkItem),
			URLTitle: "Open in S.R.C."}, false
	}
	return Answer{}, true
}

// outsideQuestion refuses a question that does not come from the workspace of the app, and
// records one from another workspace.
func (s *Slack) outsideQuestion(ctx context.Context, q Question) (Answer, bool) {
	switch place := s.placeOf(ctx, q.Account); place {
	case inWorkspace:
		return Answer{}, false
	case otherWorkspace:
		return s.service.refuseQuestion(q, "chatops", questionOutside[place]), true
	default:
		return Answer{Text: questionOutside[place]}, true
	}
}

// threadRequest returns the work item of the request that starts a thread, or the answer
// that says to ask in the thread of a request.
func (s *Slack) threadRequest(ctx context.Context, thread Posted) (string, Answer, bool) {
	if thread.Place == "" || thread.Message == "" {
		return "", Answer{Text: askInThread}, false
	}
	workItem, err := s.service.requestIn(ctx, "slack", thread)
	if errors.Is(err, sql.ErrNoRows) {
		return "", Answer{Text: askInThread}, false
	}
	if err != nil {
		slog.Error("chat question: read the request of a thread", "error", err)
		return "", Answer{Text: "The control plane could not read the request of this " +
			"thread. Try again."}, false
	}
	return workItem, Answer{}, true
}

// questionChecks runs the checks of a question of the button or of the form of Ask: the
// workspace of the account, the request of the message, then the checks of the shared part.
func (s *Slack) questionChecks(ctx context.Context, q Question, thread Posted) (
	orchestrator.User, Answer, bool) {
	if answer, refused := s.outsideQuestion(ctx, q); refused {
		return orchestrator.User{}, answer, false
	}
	workItem, answer, ok := s.threadRequest(ctx, thread)
	if !ok {
		return orchestrator.User{}, answer, false
	}
	if workItem != q.WorkItem {
		return orchestrator.User{}, Answer{Text: askInThread}, false
	}
	return s.service.asker(ctx, q)
}

// question returns the question of a submission of the modal of Ask and the message of its
// request, or false when the submission names no request.
func (p slackClick) question() (Question, Posted, bool) {
	parts := strings.Fields(p.View.PrivateMetadata)
	if p.View.CallbackID != slackAskView || len(parts) != 3 {
		return Question{}, Posted{}, false
	}
	text := strings.TrimSpace(p.View.State.Values[questionBlock][questionBlock].Value)
	return Question{Account: p.account(), WorkItem: parts[0], Text: text, Via: viaForm},
		Posted{Place: parts[1], Message: parts[2]}, true
}

// questionAck refuses in the form a submission of the modal of Ask that S.R.C. does not
// answer: one that names no request, one with no question or a question that is too long,
// and one from another workspace than the one of the app, which the work after the ack
// records. Another submission goes on to its answer after the ack.
func (s *Slack) questionAck(p slackClick) (map[string]any, func(context.Context)) {
	q, thread, ok := p.question()
	switch {
	case !ok:
		return formErrors(questionBlock, "This form names no request. Click Ask on the "+
			"request again."), nil
	case q.Text == "":
		return formErrors(questionBlock, "Write the question."), nil
	case utf8.RuneCountInString(q.Text) > questionLimit:
		return formErrors(questionBlock, askTooLong), nil
	case s.foreignForm(q.Account):
		slog.Warn("chat question: a form of Ask from another workspace is refused",
			"workspace", q.Account.Workspace)
		return formErrors(questionBlock, questionOutside[otherWorkspace]),
			func(ctx context.Context) { s.outsideQuestion(ctx, q) }
	}
	return nil, func(ctx context.Context) { s.asked(ctx, q, thread) }
}

// asked answers a submission of the modal of Ask in the thread of its request, or tells the
// person in the channel why S.R.C. does not answer it.
func (s *Slack) asked(ctx context.Context, q Question, thread Posted) {
	ctx, cancel := context.WithTimeout(ctx, slackAskWait)
	defer cancel()
	user, answer, ok := s.questionChecks(ctx, q, thread)
	if ok {
		answer, ok = s.service.accept(q, user)
	}
	if ok {
		s.answerInThread(ctx, q, user, thread)
		return
	}
	if err := s.ephemeral(ctx, Posted{Place: thread.Place}, q.Account.ID, answer); err != nil {
		slog.Warn("chat question: the private answer in Slack was not sent", "error", err)
	}
}

// mentioned answers a mention of the app in the thread of a request. A mention elsewhere,
// of an account with no link or over the limit gets an answer that only the person sees.
func (s *Slack) mentioned(ctx context.Context, p slackEvent) {
	if p.Event.User == "" || p.Event.Channel == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, slackAskWait)
	defer cancel()
	q := Question{Account: Account{Platform: "slack", Workspace: p.TeamID, ID: p.Event.User,
		Name: p.Event.User}, Via: viaMention}
	thread := Posted{Place: p.Event.Channel, Message: p.Event.ThreadTS}
	user, answer, ok := s.mentionChecks(ctx, &q, thread, p.Event.Text)
	if ok {
		answer, ok = s.service.accept(q, user)
	}
	if ok {
		s.answerInThread(ctx, q, user, thread)
		return
	}
	if err := s.ephemeral(ctx, thread, p.Event.User, answer); err != nil {
		slog.Warn("chat question: the private answer in Slack was not sent", "error", err)
	}
}

// mentionChecks runs the checks of a mention: the workspace of the account, the request of
// the thread and the text, then the checks of the shared part. It sets the work item and
// the text of the question.
func (s *Slack) mentionChecks(ctx context.Context, q *Question, thread Posted,
	text string) (orchestrator.User, Answer, bool) {
	if answer, refused := s.outsideQuestion(ctx, *q); refused {
		return orchestrator.User{}, answer, false
	}
	workItem, answer, ok := s.threadRequest(ctx, thread)
	if !ok {
		return orchestrator.User{}, answer, false
	}
	q.WorkItem, q.Text = workItem, s.withoutMention(ctx, text)
	switch {
	case q.Text == "":
		return orchestrator.User{}, Answer{Text: askEmpty}, false
	case utf8.RuneCountInString(q.Text) > questionLimit:
		return orchestrator.User{}, Answer{Text: askTooLong}, false
	}
	return s.service.asker(ctx, *q)
}

// withoutMention returns the text of a mention without the mentions of the app.
func (s *Slack) withoutMention(ctx context.Context, text string) string {
	bot, err := s.botUser(ctx)
	if err != nil {
		slog.Warn("slack: the bot user of the app is not known; the question keeps the "+
			"mention", "error", err)
	}
	if bot != "" {
		text = strings.ReplaceAll(text, "<@"+bot+">", "")
	}
	return strings.TrimSpace(text)
}

// answerInThread posts "Working…" into the thread of the request, asks the agent, and puts
// the answer in the place of "Working…". A question of the form is repeated above its
// answer, since nobody else saw it; a mention is in the thread already.
func (s *Slack) answerInThread(ctx context.Context, q Question, user orchestrator.User,
	thread Posted) {
	lead := ""
	if q.Via == viaForm {
		lead = "*" + slackEscape(user.Display) + " asked:* " +
			cutEscaped(slackEscape(scrub.Text(q.Text)), slackEchoLimit) + "\n"
	}
	reply, err := s.call(ctx, s.config.BotToken, "chat.postMessage", map[string]any{
		"channel": thread.Place, "thread_ts": thread.Message, "text": lead + slackWorking})
	if err != nil {
		slog.Warn("chat question: the reply is not in the thread of the request in Slack",
			"work_item", q.WorkItem, "error", err)
		return
	}
	text := s.service.answer(ctx, q, user)
	// The answer can take longer than the checks: the change of the reply gets its own time.
	update, cancel := context.WithTimeout(context.WithoutCancel(ctx), slackAskWait)
	defer cancel()
	if _, err := s.call(update, s.config.BotToken, "chat.update", map[string]any{
		"channel": reply.Channel, "ts": reply.TS,
		"text": threadAnswer(lead, text, s.service.workLink(q.WorkItem), q.WorkItem)}); err != nil {
		slog.Warn("chat question: the answer did not replace Working in Slack",
			"work_item", q.WorkItem, "error", err)
	}
}

// threadAnswer is the text of an answer in the thread: the lead and the answer. An answer
// that is too long for a message of Slack is cut, with a link to the page of the work item,
// which shows the whole answer.
func threadAnswer(lead, answer, link, workItem string) string {
	text := lead + slackEscape(answer)
	if utf8.RuneCountInString(text) <= slackTextLimit {
		return text
	}
	more := "\n<" + link + "|Read the whole answer on the page of " + workItem + ">"
	return cutEscaped(text, slackTextLimit-utf8.RuneCountInString(more)) + more
}

// cutEscaped shortens a text that slackEscape made to limit characters, as cut does, and
// does not leave half of an escape such as &amp; at the end.
func cutEscaped(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	kept := string([]rune(text)[:limit-3])
	if amp := strings.LastIndex(kept, "&"); amp >= 0 && !strings.Contains(kept[amp:], ";") {
		kept = kept[:amp]
	}
	return kept + "..."
}
