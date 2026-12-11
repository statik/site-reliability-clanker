package chatops

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// The request for approval in Slack, in Block Kit. The limits come from the reference pages
// of Block Kit (docs.slack.dev, read on 2026-12-10):
//   - https://docs.slack.dev/reference/block-kit/blocks/section-block: a text of 3000
//     characters, 10 fields of 2000 characters each
//   - https://docs.slack.dev/reference/block-kit/blocks/context-block: 10 elements
//   - https://docs.slack.dev/reference/block-kit/block-elements/button-element: a text of
//     75 characters, a value of 2000
//   - https://docs.slack.dev/reference/block-kit/composition-objects/confirmation-dialog-object:
//     a title of 100 characters, a plain_text text of 300, buttons of 30
//
// A header block holds 150 characters of plain text.

const (
	slackHeaderLimit  = 150
	slackSectionLimit = 3000
	slackFieldLimit   = 2000
	slackFieldsLimit  = 10
	// slackConfirmLimit is the most characters of the text of a confirmation dialog.
	slackConfirmLimit = 300
	// slackShortCommit and slackShortBinding are how many characters of the commit and of
	// the binding the request shows. The page of the work item shows 10 of the commit.
	slackShortCommit  = 10
	slackShortBinding = 12
)

// cut shortens text to limit characters, with "..." at the end of a text that was longer.
func cut(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit-3]) + "..."
}

// slackEscape makes text safe for a mrkdwn field, where & < > have a meaning.
func slackEscape(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
}

func plainText(text string) map[string]any {
	return map[string]any{"type": "plain_text", "text": text}
}

func slackButton(text, actionID, style, value string) map[string]any {
	button := map[string]any{"type": "button", "action_id": actionID, "value": value,
		"text": plainText(text)}
	if style != "" {
		button["style"] = style
	}
	return button
}

func slackSection(text string) map[string]any {
	return map[string]any{"type": "section",
		"text": map[string]any{"type": "mrkdwn", "text": cut(text, slackSectionLimit)}}
}

// slackFields draws the facts as the fields of sections, ten in each.
func slackFields(facts [][2]string) []map[string]any {
	fields := []map[string]any{}
	for _, f := range facts {
		fields = append(fields, map[string]any{"type": "mrkdwn", "text": cut(fmt.Sprintf(
			"*%s*\n%s", slackEscape(f[0]), slackEscape(f[1])), slackFieldLimit)})
	}
	blocks := []map[string]any{}
	for start := 0; start < len(fields); start += slackFieldsLimit {
		blocks = append(blocks, map[string]any{"type": "section",
			"fields": fields[start:min(start+slackFieldsLimit, len(fields))]})
	}
	return blocks
}

// slackContext draws the commit, the short binding and the time of the request, or reports
// that the request has none of them.
func slackContext(request Request) (map[string]any, bool) {
	elements := []map[string]any{}
	add := func(label, value string, limit int) {
		if value != "" {
			elements = append(elements, map[string]any{"type": "mrkdwn",
				"text": fmt.Sprintf("%s `%s`", label, slackEscape(value[:min(len(value), limit)]))})
		}
	}
	add("Commit", request.Commit, slackShortCommit)
	add("Binding", request.Binding, slackShortBinding)
	if request.At != "" {
		elements = append(elements, map[string]any{"type": "mrkdwn",
			"text": "Requested " + slackEscape(request.At)})
	}
	return map[string]any{"type": "context", "elements": elements}, len(elements) > 0
}

// approveConfirm is the dialog that Slack shows before it sends a click on Approve. It
// repeats what the plans destroy or replace.
func approveConfirm(request Request) map[string]any {
	text := "The plans destroy or replace nothing."
	style := "primary"
	if request.DestroyCount > 0 {
		const lead = "The plans destroy or replace "
		text = lead + destroysText(request.Destroys, request.DestroyCount,
			slackConfirmLimit-len(lead))
		style = "danger"
	}
	return map[string]any{"title": plainText(cut("Approve "+request.WorkItem+"?", 100)),
		"text": plainText(cut(text, slackConfirmLimit)), "confirm": plainText("Approve"),
		"deny": plainText("Cancel"), "style": style}
}

// slackNotification draws a notification that is not a request for approval: the title, the
// body, the facts and the link. It carries no decision.
func slackNotification(m notify.Message) map[string]any {
	blocks := []map[string]any{{"type": "header",
		"text": plainText(cut(m.Title, slackHeaderLimit))}}
	if m.Body != "" {
		blocks = append(blocks, slackSection(slackEscape(m.Body)))
	}
	blocks = append(blocks, slackFields(m.Facts)...)
	open := map[string]any{"type": "button", "text": plainText("Open in S.R.C."), "url": m.Link}
	blocks = append(blocks, map[string]any{"type": "actions",
		"elements": []map[string]any{open}})
	return map[string]any{"text": m.Title, "blocks": blocks}
}

// slackBlocks draws a request. An open request of a tier that chat decides has Approve,
// with its dialog, and Reject. A closed one has the outcome in their place. A request of
// another tier has no decision. Each request has Ask and the link.
func slackBlocks(request Request, outcome string) []map[string]any {
	blocks := []map[string]any{{"type": "header",
		"text": plainText(cut(request.Title, slackHeaderLimit))}}
	if request.Sentence != "" {
		blocks = append(blocks, slackSection(slackEscape(request.Sentence)))
	}
	blocks = append(blocks, slackFields(request.Facts)...)
	if footer, ok := slackContext(request); ok {
		blocks = append(blocks, footer)
	}
	elements := []map[string]any{}
	switch {
	case outcome != "":
		blocks = append(blocks, slackSection("*"+slackEscape(outcome)+"*"))
	case request.Decide:
		value := request.WorkItem + " " + request.Binding
		approve := slackButton("Approve", slackApprove, "primary", value)
		approve["confirm"] = approveConfirm(request)
		elements = append(elements, approve, slackButton("Reject", slackReject, "danger", value))
	default:
		blocks = append(blocks, slackSection("Decide on the page that shows the whole plan. "+
			"A change of this tier cannot be decided here."))
	}
	ask := slackButton("Ask", slackAsk, "", request.WorkItem)
	open := slackButton("Open in S.R.C.", "clanker_open", "", request.WorkItem)
	open["url"] = request.Link
	return append(blocks, map[string]any{"type": "actions",
		"elements": append(elements, ask, open)})
}

// threadText is the reply in the thread of a request after a decision in Slack, such as
// "Rejected by Alice Ng: not this week". The reason is scrubbed, as a notification is.
func threadText(decision, by, comment string) string {
	text := decisionWords[decision] + " by " + slackEscape(by)
	if decision == "approve" || comment == "" {
		return text + "."
	}
	return cut(text+": "+slackEscape(scrub.Text(comment)), slackSectionLimit)
}
