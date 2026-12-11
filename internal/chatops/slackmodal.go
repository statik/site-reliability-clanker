package chatops

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// Reject asks for a reason in a modal before it decides. The modal opens with views.open
// and the trigger_id of the click, which works for 3 seconds, so it opens right after the
// ack. The submission comes as a view_submission envelope. Its ack closes the modal, or
// carries the errors of the form, which keep the modal open: a submission with no reason is
// refused there, and nothing is decided.
//
// The Slack documentation (docs.slack.dev, read on 2026-12-10):
//   - https://docs.slack.dev/surfaces/modals: the 3 seconds of a trigger_id, and
//     response_action errors with the block_id of each input in error
//   - https://docs.slack.dev/reference/methods/views.open
//   - https://docs.slack.dev/reference/views/modal-views: a title, submit and close of 24
//     characters, private_metadata of 3000
//   - https://docs.slack.dev/reference/interaction-payloads/view-interactions-payload
//   - https://docs.slack.dev/apis/events-api/using-socket-mode: an ack with a payload
//   - https://docs.slack.dev/reference/methods/chat.postEphemeral
//
// Not confirmed in the documentation: the shape of selected_option of radio buttons in
// view.state.values, which comes from the types of the Node SDK of Slack (ViewStateValue).

const (
	// slackRejectView is the callback_id of the modal of Reject.
	slackRejectView = "clanker_reject"
	// The blocks and the elements of the modal.
	choiceBlock = "decision"
	reasonBlock = "reason"
	// slackReasonLimit is the longest reason that the modal takes.
	slackReasonLimit = 2000
	slackModalTitle  = 24
)

// slackView is the part of a modal in a view_submission that the app reads.
type slackView struct {
	CallbackID      string `json:"callback_id"`
	PrivateMetadata string `json:"private_metadata"`
	State           struct {
		Values map[string]map[string]struct {
			Value          string `json:"value"`
			SelectedOption *struct {
				Value string `json:"value"`
			} `json:"selected_option"`
		} `json:"values"`
	} `json:"state"`
}

// option is an option of radio buttons.
func option(text, value, description string) map[string]any {
	return map[string]any{"text": plainText(text), "value": value,
		"description": plainText(description)}
}

// reasonView is the modal of Reject. A run of a runbook has no change to request, as on its
// page of the dashboard, so its modal offers Reject alone.
func reasonView(click Click, run bool) map[string]any {
	reject := option("Reject", "reject", "The change ends and its pull request closes.")
	options := []map[string]any{reject}
	if !run {
		options = append(options, option("Request changes", "request_changes",
			"The change waits for a new push."))
	}
	return map[string]any{"type": "modal", "callback_id": slackRejectView,
		"title":            plainText(cut("Reject "+click.WorkItem, slackModalTitle)),
		"submit":           plainText("Send"),
		"close":            plainText("Cancel"),
		"private_metadata": click.WorkItem + " " + click.Binding,
		"blocks": []map[string]any{
			slackSection("S.R.C. records the reason with the decision and posts it in the " +
				"thread of the request."),
			{"type": "input", "block_id": choiceBlock, "label": plainText("Decision"),
				"element": map[string]any{"type": "radio_buttons", "action_id": choiceBlock,
					"options": options, "initial_option": reject}},
			{"type": "input", "block_id": reasonBlock, "label": plainText("Reason"),
				"element": map[string]any{"type": "plain_text_input", "action_id": reasonBlock,
					"multiline": true, "max_length": slackReasonLimit}},
		}}
}

// askReason opens the modal of a click on Reject, when the checks of the decision pass and
// the click comes from the workspace of the app. Otherwise the person gets the answer.
func (s *Slack) askReason(ctx context.Context, click Click, p slackClick) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	answer, refused := s.reasonRefusal(ctx, click, p.TriggerID)
	if !refused {
		return
	}
	if err := s.whisper(ctx, p.ResponseURL, answer); err != nil {
		slog.Warn("chat approval: the private answer in Slack was not sent", "error", err)
	}
}

// reasonRefusal opens the modal and returns false, or returns the answer that refuses the
// click.
func (s *Slack) reasonRefusal(ctx context.Context, click Click, trigger string) (Answer, bool) {
	if answer, refused := s.refusal(ctx, click); refused {
		return answer, true
	}
	if answer, ready := s.service.Ready(ctx, click); !ready {
		return answer, true
	}
	return s.openReason(ctx, click, trigger)
}

// openReason opens the modal, or returns the answer when Slack did not open it.
func (s *Slack) openReason(ctx context.Context, click Click, trigger string) (Answer, bool) {
	wi, err := s.service.orch.Get(click.WorkItem)
	if err != nil {
		return Answer{Text: "Work item " + click.WorkItem + " does not exist."}, true
	}
	_, _, run := orchestrator.RunbookOf(wi)
	_, err = s.call(ctx, s.config.BotToken, "views.open", map[string]any{
		"trigger_id": trigger, "view": reasonView(click, run)})
	if err != nil {
		slog.Warn("chat approval: Slack did not open the modal of Reject", "error", err)
		return Answer{Text: "Slack did not open the form for the reason. Nothing was " +
			"decided. Click Reject again, or decide on the page.",
			URL: s.service.workLink(click.WorkItem), URLTitle: "Open in S.R.C."}, true
	}
	return Answer{}, false
}

// submission returns the decision of a submission of the modal of Reject, or false when the
// submission names no request.
func (p slackClick) submission() (Click, bool) {
	workItem, binding, found := strings.Cut(p.View.PrivateMetadata, " ")
	if p.View.CallbackID != slackRejectView || !found || workItem == "" {
		return Click{}, false
	}
	values := p.View.State.Values
	decision := "reject"
	if chosen := values[choiceBlock][choiceBlock].SelectedOption; chosen != nil &&
		chosen.Value == "request_changes" {
		decision = chosen.Value
	}
	reason := strings.TrimSpace(values[reasonBlock][reasonBlock].Value)
	return Click{Account: p.account(), WorkItem: workItem, Binding: binding,
		Decision: decision, Comment: reason}, true
}

// formErrors is the ack of a submission that the form refuses: the modal stays open and
// shows the text below the input of the block.
func formErrors(block, text string) map[string]any {
	return map[string]any{"response_action": "errors", "errors": map[string]string{block: text}}
}

// ackPayload returns what the ack of an envelope carries, and the work that goes on after
// the ack, or nil for none. Only the submission of a form can have a payload: the errors of
// a form that the app refuses. It reads no network, so that the ack is at once.
func (s *Slack) ackPayload(kind string, payload json.RawMessage) (map[string]any,
	func(context.Context)) {
	var p slackClick
	if kind != "interactive" || json.Unmarshal(payload, &p) != nil ||
		p.Type != "view_submission" {
		return nil, func(ctx context.Context) { s.receive(ctx, kind, payload) }
	}
	switch p.View.CallbackID {
	case slackRejectView:
		return s.reasonAck(p)
	case slackAskView:
		return s.questionAck(p)
	}
	return nil, nil
}

// foreignForm reports whether a form comes from an install across an organization or from
// another workspace than the one of the app, as far as the app knows it with no network.
func (s *Slack) foreignForm(a Account) bool {
	team := s.knownTeam()
	return a.Workspace == "" || (team != "" && a.Workspace != team)
}

// reasonAck refuses in the form a submission of the modal of Reject that decides nothing:
// one that names no request, one with no reason, and one from another workspace than the
// one of the app, which the work after the ack records. Another submission goes on to its
// decision after the ack.
func (s *Slack) reasonAck(p slackClick) (map[string]any, func(context.Context)) {
	click, ok := p.submission()
	switch {
	case !ok:
		return formErrors(reasonBlock, "This form names no request. Click Reject on the "+
			"request again."), nil
	case click.Comment == "":
		return formErrors(reasonBlock, "Give the reason. S.R.C. records it with the "+
			"decision."), nil
	case s.foreignForm(click.Account):
		slog.Warn("chat approval: a form of Reject from another workspace is refused",
			"workspace", click.Account.Workspace)
		return formErrors(choiceBlock, decisionOutside[otherWorkspace]),
			func(ctx context.Context) { s.refusal(ctx, click) }
	}
	return nil, func(ctx context.Context) { s.submitted(ctx, click) }
}

// submitted decides a submission of the modal of Reject that the ack let through, and
// tells the person the result in a message that only that person sees, in the channel of
// the request.
func (s *Slack) submitted(ctx context.Context, click Click) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	answer, refused := s.refusal(ctx, click)
	if !refused {
		answer = s.service.Decide(ctx, click)
	}
	posted, err := s.service.posted(ctx, "slack", click.WorkItem, click.Binding)
	if err == nil {
		err = s.ephemeral(ctx, Posted{Place: posted.Place}, click.Account.ID, answer)
	}
	if err != nil {
		slog.Warn("chat approval: the private answer in Slack was not sent", "error", err)
	}
	if answer.Decided {
		s.after(ctx, click, answer)
	}
}

// ephemeral sends an answer that only one person sees, in a channel where that person is,
// and in the thread of where.Message when it is set.
func (s *Slack) ephemeral(ctx context.Context, where Posted, user string, answer Answer) error {
	payload := map[string]any{"channel": where.Place, "user": user, "text": answerText(answer)}
	if where.Message != "" {
		payload["thread_ts"] = where.Message
	}
	_, err := s.call(ctx, s.config.BotToken, "chat.postEphemeral", payload)
	return err
}

// reply posts a text in the thread of a request.
func (s *Slack) reply(ctx context.Context, posted Posted, text string) error {
	_, err := s.call(ctx, s.config.BotToken, "chat.postMessage", map[string]any{
		"channel": posted.Place, "thread_ts": posted.Message, "text": text})
	if err != nil {
		return fmt.Errorf("post in the thread of the request: %w", err)
	}
	return nil
}
