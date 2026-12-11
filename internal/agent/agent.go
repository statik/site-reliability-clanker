package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/monitor"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/scrub"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// Roles of the agent. Each role has its own tool set, and that tool set is its boundary.
const (
	RoleTriage       = "triage"
	RoleAuthor       = "author"
	RoleExplainer    = "explainer"
	RoleInvestigator = "investigator"
	RoleReviewer     = "reviewer"
)

// Clock gives the virtual time.
type Clock interface{ Now() time.Time }

// Agent runs the model loops for every role.
type Agent struct {
	DB      *sql.DB
	Audit   *audit.Log
	Orch    *orchestrator.Orchestrator
	Forge   *forge.Forge
	Monitor *monitor.Monitor
	Clock   Clock
	LLM     LLM
	// App is the application pack. Its names go into the prompts of the roles.
	App pack.Pack
	// Models maps a role to the name of a model on the endpoint of the LLM.
	Models map[string]string
	// DailyBudgetUSD stops model calls for the day when the spend reaches it.
	DailyBudgetUSD float64
	// DailyBudgetTokens stops model calls for the day when the calls that report no cost
	// reach this number of tokens. Zero means no limit.
	DailyBudgetTokens int64
}

// forPack returns the agent of a pack of the catalog: the roles read its names, and the
// monitor probes it. A name that the catalog does not have gives the agent itself.
func (a *Agent) forPack(name string) *Agent {
	if a.Orch == nil {
		return a
	}
	entry, ok := a.Orch.Catalog[name]
	if !ok {
		return a
	}
	other := *a
	other.App = entry.Pack
	if a.Monitor != nil {
		other.Monitor = a.Monitor.ForPack(entry.Pack)
	}
	return &other
}

// forFinding returns the agent of the pack that a finding names (detail "pack"), or the
// agent itself for a finding of no pack.
func (a *Agent) forFinding(f detect.Finding) *Agent {
	name, _ := f.Detail["pack"].(string)
	return a.forPack(name)
}

// DefaultDailyTokens is the daily token limit for calls that report no cost. An endpoint
// that the operator runs reports no cost, so the limit in USD never stops a loop there.
const DefaultDailyTokens = 5_000_000

// DefaultModels are the OpenRouter models for each role.
func DefaultModels() map[string]string {
	return map[string]string{
		RoleTriage:       "anthropic/claude-haiku-5.5",
		RoleExplainer:    "anthropic/claude-haiku-5.5",
		RoleAuthor:       "anthropic/claude-sonnet-5.5",
		RoleInvestigator: "anthropic/claude-sonnet-5.5",
		RoleReviewer:     "anthropic/claude-sonnet-5.5",
	}
}

// DefaultBedrockModels are the inference profiles of Amazon Bedrock for each role, with
// the split of DefaultModels. The us. profiles serve a region in the United States.
func DefaultBedrockModels() map[string]string {
	return map[string]string{
		RoleTriage:       "us.anthropic.claude-haiku-5-5",
		RoleExplainer:    "us.anthropic.claude-haiku-5-5",
		RoleAuthor:       "us.anthropic.claude-sonnet-5-5",
		RoleInvestigator: "us.anthropic.claude-sonnet-5-5",
		RoleReviewer:     "us.anthropic.claude-sonnet-5-5",
	}
}

func (a *Agent) now() string { return store.FormatTime(a.Clock.Now()) }

func (a *Agent) spentToday() (float64, error) {
	day := a.now()[:10]
	var spent sql.NullFloat64
	err := a.DB.QueryRow(`SELECT SUM(cost_usd) FROM agent_calls WHERE at >= $1`, day).Scan(&spent)
	if err != nil {
		return 0, fmt.Errorf("read inference spend: %w", err)
	}
	return spent.Float64, nil
}

// unpricedTokensToday counts the tokens of the calls of today that report no cost. Replay
// calls record zero tokens, so they add nothing.
func (a *Agent) unpricedTokensToday() (int64, error) {
	day := a.now()[:10]
	var tokens int64
	err := a.DB.QueryRow(`SELECT COALESCE(SUM(prompt_tokens + completion_tokens), 0)::BIGINT
		FROM agent_calls WHERE at >= $1 AND cost_usd = 0`, day).Scan(&tokens)
	if err != nil {
		return 0, fmt.Errorf("read the tokens of calls with no cost: %w", err)
	}
	return tokens, nil
}

// usage is the model use of one day.
type usage struct {
	spentUSD       float64
	unpricedTokens int64
}

// BudgetError is the error of a model call that a daily limit stops. Its text says which
// limit, and a person may read it.
type BudgetError struct{ text string }

func (e *BudgetError) Error() string { return e.text }

// budgetReached says which daily limit stops the next call. The summary is for the audit
// log and the error is for the caller. Both are empty when no limit is reached.
func (a *Agent) budgetReached(used usage) (summary string, err error) {
	if a.DailyBudgetUSD > 0 && used.spentUSD >= a.DailyBudgetUSD {
		return fmt.Sprintf("Inference spend cap reached: %.2f of %.2f USD today", used.spentUSD,
				a.DailyBudgetUSD),
			&BudgetError{fmt.Sprintf("the inference budget of %.2f USD for today is spent",
				a.DailyBudgetUSD)}
	}
	if a.DailyBudgetTokens > 0 && used.unpricedTokens >= a.DailyBudgetTokens {
		return fmt.Sprintf("Inference token cap reached: %d of %d tokens with no cost today",
				used.unpricedTokens, a.DailyBudgetTokens),
			&BudgetError{fmt.Sprintf("the inference budget of %d tokens for today is spent on "+
				"calls with no cost", a.DailyBudgetTokens)}
	}
	return "", nil
}

// complete sends one request for a role, enforces the budget, puts the name of the pack in
// the replay key, scrubs the input and the answer, and records the call with its transcript.
// Each message passes the scrubber once: a message that dataMessage or an earlier call
// scrubbed is not scrubbed again.
func (a *Agent) complete(ctx context.Context, role, workItem string, req Request) (Response, error) {
	spent, err := a.spentToday()
	if err != nil {
		return Response{}, err
	}
	tokens, err := a.unpricedTokensToday()
	if err != nil {
		return Response{}, err
	}
	if summary, err := a.budgetReached(usage{spentUSD: spent, unpricedTokens: tokens}); err != nil {
		a.emit(audit.Event{Type: "agent.budget_reached", Actor: role, WorkItem: workItem,
			Summary: summary})
		return Response{}, err
	}
	req.Model = a.Models[role]
	if req.ReplayKey != "" {
		req.ReplayKey = a.App.Name + "_" + req.ReplayKey
	}
	scrubInput(req.Messages)
	resp, err := a.LLM.Complete(ctx, req)
	if err != nil {
		return Response{}, err
	}
	scrubOutput(&resp.Message)
	transcript, _ := json.Marshal(map[string]any{"request": req.Messages,
		"response": resp.Message, "replay_key": req.ReplayKey, "step": req.Step})
	if _, err := a.DB.Exec(`INSERT INTO agent_calls (role, work_item, model, mode,
		prompt_tokens, completion_tokens, cost_usd, transcript, at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		role, workItem, resp.Model, a.LLM.Mode(), resp.PromptTokens, resp.CompletionTokens,
		resp.CostUSD, string(transcript), a.now()); err != nil {
		return Response{}, fmt.Errorf("record agent call: %w", err)
	}
	return resp, nil
}

// scrubInput scrubs the text of each message that did not pass the scrubber yet, and marks
// it. The loop of the Author sends its messages again with each request, and the mark keeps
// a second pass away from them.
func scrubInput(messages []ChatMessage) {
	for i := range messages {
		message := &messages[i]
		if !message.scrubbed {
			message.Content, message.scrubbed = scrub.Text(message.Content), true
		}
	}
}

// scrubOutput scrubs an answer. Every role gets its answer from complete, and the transcript
// is the stored record. A model can repeat a secret that passed the scrubber on the way in,
// so the answer and the arguments of each tool call are scrubbed before any other code reads
// them.
func scrubOutput(message *ChatMessage) {
	message.Content = scrubAnswer(message.Content)
	for i := range message.ToolCalls {
		call := &message.ToolCalls[i]
		call.Function.Arguments = scrubAnswer(call.Function.Arguments)
	}
	message.scrubbed = true
}

// dataMessage is a user message with untrusted data: the text, then the data in a frame.
// The text passes the scrubber here and the data in frame, so complete does not scrub the
// message again. A second pass over the JSON of the frame would read an escaped line end
// as a part of a value, and a replacement would take the start of the next line.
func dataMessage(text string, data any) ChatMessage {
	return ChatMessage{Role: "user", Content: scrub.Text(text) + frame(data), scrubbed: true}
}

// frame wraps untrusted input for a model. Each string of the input passes the scrubber
// before the input is JSON: the rules read the text, not the escaped form of it, and a
// replacement stays inside its string. json.Marshal writes < and > as escapes, so no text
// inside the value can close the <data> element.
func frame(value any) string {
	raw, err := json.Marshal(value)
	if err == nil {
		raw, err = scrub.JSON(raw)
	}
	if err != nil {
		raw = []byte(`"input could not be encoded"`)
	}
	return "<data>" + string(raw) + "</data>"
}

func (a *Agent) emit(e audit.Event) {
	a.Audit.MustAppend(e)
}

// Call is one recorded model call.
type Call struct {
	ID               int64   `json:"id"`
	Role             string  `json:"role"`
	WorkItem         string  `json:"work_item"`
	Model            string  `json:"model"`
	Mode             string  `json:"mode"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	Transcript       any     `json:"transcript"`
	At               string  `json:"at"`
}

// Calls returns the newest model calls. A work item filter is optional.
func (a *Agent) Calls(workItem string, limit int) ([]Call, error) {
	query := `SELECT id, role, work_item, model, mode, prompt_tokens, completion_tokens,
		cost_usd, transcript, at FROM agent_calls`
	args := []any{}
	if workItem != "" {
		query += ` WHERE work_item = $1`
		args = append(args, workItem)
	}
	args = append(args, limit)
	rows, err := a.DB.Query(query+fmt.Sprintf(` ORDER BY id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, fmt.Errorf("list agent calls: %w", err)
	}
	defer rows.Close()
	calls := []Call{}
	for rows.Next() {
		var c Call
		var transcript string
		if err := rows.Scan(&c.ID, &c.Role, &c.WorkItem, &c.Model, &c.Mode, &c.PromptTokens,
			&c.CompletionTokens, &c.CostUSD, &transcript, &c.At); err != nil {
			return nil, fmt.Errorf("scan agent call: %w", err)
		}
		if err := json.Unmarshal([]byte(transcript), &c.Transcript); err != nil {
			c.Transcript = transcript
		}
		calls = append(calls, c)
	}
	return calls, rows.Err()
}

// detailKey gives the part of a replay key that identifies the change, for example the
// target version of an application upgrade.
func detailKey(wi orchestrator.WorkItem, plans []orchestrator.Plan) string {
	for _, p := range plans {
		for _, rc := range p.Facts.Resources {
			for _, detail := range rc.Details {
				path, change, _ := strings.Cut(detail, ": ")
				_, after, ok := strings.Cut(change, " → ")
				if !ok {
					continue
				}
				if strings.HasSuffix(path, "image.tag") {
					return after
				}
				if strings.HasSuffix(path, "container.image") {
					_, tag, _ := strings.Cut(after, ":")
					return strings.TrimSuffix(tag, "-alpine")
				}
			}
		}
	}
	return ""
}

// deferredLayers returns the layers of a work item that have no plan yet.
func deferredLayers(wi orchestrator.WorkItem, plans []orchestrator.Plan) []string {
	planned := map[string]bool{}
	for _, p := range plans {
		planned[p.Layer] = true
	}
	deferred := []string{}
	for _, layer := range wi.Layers {
		if !planned[layer] {
			deferred = append(deferred, layer)
		}
	}
	return deferred
}

// Explain writes the prose of the approval page. It is the Explain hook of the orchestrator.
// Without a recording in replay mode it returns the template text.
func (a *Agent) Explain(ctx context.Context, wi orchestrator.WorkItem,
	plans []orchestrator.Plan) (orchestrator.Explanation, error) {
	if len(wi.Packs) == 1 {
		a = a.forPack(wi.Packs[0])
	}
	deferred := deferredLayers(wi, plans)
	detail := detailKey(wi, plans)
	input := map[string]any{"title": wi.Title, "kind": wi.Kind, "env": wi.Env,
		"layers": wi.Layers, "tier": wi.Tier, "tier_rule": wi.TierRule, "trigger": wi.Trigger,
		"plans": plans, "deferred_layers": deferred}
	note, err := a.Forge.ReadFile(a.App.Releases.Repository, "main", a.App.ReleaseNote(detail))
	if err == nil {
		input["release_note"] = scrub.Cut(note, 4000)
	}
	key := "explain_" + wi.Kind
	if detail != "" {
		key += "_" + detail
	}
	resp, err := a.complete(ctx, RoleExplainer, wi.ID, Request{ReplayKey: key, JSON: true,
		Messages: []ChatMessage{
			{Role: "system", Content: explainerSystem},
			dataMessage("", input),
		}})
	if errors.Is(err, ErrNoRecording) {
		return orchestrator.TemplateExplanation(wi, plans), nil
	}
	if err != nil {
		return orchestrator.Explanation{}, err
	}
	var explanation orchestrator.Explanation
	content, err := firstObject(resp.Message.Content)
	if err == nil {
		err = json.Unmarshal([]byte(content), &explanation)
	}
	if err != nil {
		return orchestrator.Explanation{}, fmt.Errorf("the explainer did not return the JSON "+
			"object: %w", err)
	}
	if explanation.Sentence == "" {
		return orchestrator.Explanation{}, fmt.Errorf("the explainer returned no sentence")
	}
	explanation.Source = resp.Model
	a.emit(audit.Event{Type: "agent.explained", Actor: RoleExplainer, Env: wi.Env,
		WorkItem: wi.ID, Summary: "Explainer wrote the approval summary",
		Data: map[string]any{"model": resp.Model, "mode": a.LLM.Mode(),
			"cost_usd": resp.CostUSD}})
	return explanation, nil
}
