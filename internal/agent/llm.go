// Package agent is the agent runtime. The model proposes and explains. It has no tool that
// applies a change, approves a change or reads a credential.
package agent

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// ChatMessage is one message of an OpenAI-compatible chat completion.
type ChatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// converse is the turn as Amazon Bedrock wrote it, with its thinking blocks. The next
	// request of the loop sends it back unchanged. No record holds it.
	converse []types.ContentBlock
	// scrubbed marks a message whose text passed the scrubber. Agent.complete scrubs each
	// other message, so each message passes the scrubber once.
	scrubbed bool
}

// ToolCall is a request of the model to run a typed tool.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Tool describes a typed tool to the model.
type Tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

// Request is one completion request.
type Request struct {
	Model    string
	Messages []ChatMessage
	Tools    []Tool
	// ReplayKey selects the recording in replay mode. Agent.complete puts the name of the
	// pack and "_" in front of it, so that a pack never replays the answers about another.
	ReplayKey string
	// Step is the index of this request inside one agent loop.
	Step int
	// JSON asks for one JSON object as the answer, for a request with no tools. Gemini on
	// Vertex AI takes it as a response format. The other modes rely on the prompt.
	JSON bool
}

// Response is one completion.
type Response struct {
	Message          ChatMessage
	Model            string
	PromptTokens     int
	CompletionTokens int
	CostUSD          float64
}

// LLM produces completions.
type LLM interface {
	Mode() string
	Complete(ctx context.Context, req Request) (Response, error)
}

// localMaxTokens is the answer limit for an endpoint that the operator runs. The default
// limit of such an endpoint can cut an answer in the middle of its JSON object.
const localMaxTokens = 8192

// Chat calls the chat completions route of an OpenAI-compatible endpoint.
type Chat struct {
	APIKey  string
	BaseURL string
	// name is the name of the endpoint in an error message.
	name string
	mode string
	// openRouter adds the request fields that only OpenRouter reads.
	openRouter bool
	// maxTokens is the answer limit in the request. Zero sends no limit.
	maxTokens int
	client    http.Client
	// vertex marks the mode vertex. Project and Location are its settings. auth gives the
	// token. backoff is the wait before the first new try of a throttled call.
	vertex            bool
	Project, Location string
	auth              *vertexAuth
	backoff           time.Duration
}

// NewOpenRouter returns a client for the OpenRouter API.
func NewOpenRouter(apiKey string) *Chat {
	return &Chat{APIKey: apiKey, BaseURL: "https://openrouter.ai/api/v1", name: "OpenRouter",
		mode: "openrouter", openRouter: true, client: http.Client{Timeout: 120 * time.Second}}
}

// NewLocal returns a client for an OpenAI-compatible endpoint at baseURL, for example a
// model server on the same host. The key is optional. A local model is slow, so the
// timeout is 10 minutes.
func NewLocal(baseURL, apiKey string) *Chat {
	return &Chat{APIKey: apiKey, BaseURL: strings.TrimRight(baseURL, "/"),
		name: "The model endpoint " + baseURL, mode: "local", maxTokens: localMaxTokens,
		client: http.Client{Timeout: 10 * time.Minute}}
}

// Mode implements LLM.
func (c *Chat) Mode() string { return c.mode }

func (c *Chat) newRequest(ctx context.Context, req Request,
	token string) (*http.Request, error) {
	payload := map[string]any{"model": req.Model, "messages": req.Messages}
	if c.vertex {
		payload["model"] = vertexModel(req.Model)
		if req.JSON && len(req.Tools) == 0 {
			payload["response_format"] = map[string]string{"type": "json_object"}
		}
	}
	if c.openRouter {
		payload["usage"] = map[string]any{"include": true}
	}
	if c.maxTokens > 0 {
		payload["max_tokens"] = c.maxTokens
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode the model request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build the model request: %w", err)
	}
	if token == "" {
		token = c.APIKey
	}
	if token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.openRouter {
		httpReq.Header.Set("X-Title", "site-reliability-clanker")
	}
	return httpReq, nil
}

// exchange sends the request and returns the status and the body. In the mode vertex it
// takes a fresh token after a 401 and tries again once, and it tries again after a 429 or a
// 503 with a growing wait.
func (c *Chat) exchange(ctx context.Context, req Request) (int, []byte, error) {
	state := &vertexTries{wait: c.backoff}
	if c.vertex {
		var err error
		if state.token, err = c.auth.bearer(ctx, false); err != nil {
			return 0, nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		status, raw, err := c.send(ctx, req, state.token)
		if err != nil || !c.vertex {
			return status, raw, err
		}
		again, err := c.retry(ctx, status, attempt, state)
		if err != nil {
			return 0, nil, err
		}
		if !again {
			return status, raw, nil
		}
	}
}

// vertexTries is what exchange keeps between the tries: the token, whether the token was
// refreshed already, and the wait before the next try.
type vertexTries struct {
	token     string
	refreshed bool
	wait      time.Duration
}

// retry decides after a status whether exchange tries again. After a 401 it takes a fresh
// token, once. After a 429 or a 503 it waits and doubles the wait.
func (c *Chat) retry(ctx context.Context, status, attempt int, state *vertexTries) (bool, error) {
	switch {
	case status == http.StatusUnauthorized && !state.refreshed:
		state.refreshed = true
		var err error
		if state.token, err = c.auth.bearer(ctx, true); err != nil {
			return false, err
		}
		return true, nil
	case isBusyStatus(status) && attempt < vertexRetries:
		if err := c.pause(ctx, state.wait); err != nil {
			return false, err
		}
		state.wait *= 2
		return true, nil
	}
	return false, nil
}

// isBusyStatus reports whether the status means that the service is busy and a new try can
// work.
func isBusyStatus(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

// pause waits for the time given, or until ctx ends.
func (c *Chat) pause(ctx context.Context, wait time.Duration) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait to call %s again: %w", c.name, ctx.Err())
	case <-time.After(wait):
		return nil
	}
}

func (c *Chat) send(ctx context.Context, req Request, token string) (int, []byte, error) {
	httpReq, err := c.newRequest(ctx, req, token)
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return 0, nil, fmt.Errorf("call %s with model %s: %w", c.name, req.Model, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("read the response of %s: %w", c.name, err)
	}
	return resp.StatusCode, raw, nil
}

// statusError says what a status that is not 200 means for the person.
func (c *Chat) statusError(status int, model string, raw []byte) error {
	hint := "Check the key and the model name"
	if c.vertex {
		hint = "Check the model name, the project and the location, and that the service " +
			"account of the instance has the permission aiplatform.endpoints.predict on the " +
			"project, which the home stack grants"
		if status == http.StatusNotFound {
			hint = "This model is not available in this project: set another model for the " +
				"role (CLANKER_LLM_MODEL_<ROLE>)"
		}
	}
	return fmt.Errorf("%s answered %d for model %s: %s. %s", c.name, status, model,
		truncate(string(raw), 300), hint)
}

// Complete implements LLM.
func (c *Chat) Complete(ctx context.Context, req Request) (Response, error) {
	status, raw, err := c.exchange(ctx, req)
	if err != nil {
		return Response{}, err
	}
	if status != http.StatusOK {
		return Response{}, c.statusError(status, req.Model, raw)
	}
	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message ChatMessage `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int     `json:"prompt_tokens"`
			CompletionTokens int     `json:"completion_tokens"`
			Cost             float64 `json:"cost"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Response{}, fmt.Errorf("decode the response of %s: %w", c.name, err)
	}
	if len(parsed.Choices) == 0 {
		return Response{}, fmt.Errorf("%s gave no choices for model %s", c.name, req.Model)
	}
	// The approval page shows the model name as the source of the text.
	if parsed.Model == "" {
		parsed.Model = req.Model
	}
	resp := Response{Message: parsed.Choices[0].Message, Model: parsed.Model,
		PromptTokens: parsed.Usage.PromptTokens, CompletionTokens: parsed.Usage.CompletionTokens,
		CostUSD: parsed.Usage.Cost}
	if c.vertex {
		resp.CostUSD = vertexCost(req.Model, c.Location, resp.PromptTokens, resp.CompletionTokens)
	}
	return resp, nil
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "..."
}

//go:embed replay/*.json
var recordings embed.FS

// Replay answers from recorded model responses, so the demo runs without a key or network.
type Replay struct{}

// Mode implements LLM.
func (Replay) Mode() string { return "replay" }

// ErrNoRecording means that replay mode has no recorded response for a request.
var ErrNoRecording = fmt.Errorf("no recorded response")

// Complete implements LLM. The recording for a key is a list of assistant messages, one for
// each step of the loop.
func (Replay) Complete(_ context.Context, req Request) (Response, error) {
	name := "replay/" + strings.NewReplacer("/", "_", ":", "_", " ", "-").Replace(req.ReplayKey) +
		".json"
	raw, err := recordings.ReadFile(name)
	if err != nil {
		return Response{}, fmt.Errorf("%w for key %q", ErrNoRecording, req.ReplayKey)
	}
	var steps []ChatMessage
	if err := json.Unmarshal(raw, &steps); err != nil {
		return Response{}, fmt.Errorf("decode recording %s: %w", name, err)
	}
	if req.Step >= len(steps) {
		return Response{}, fmt.Errorf("%w for key %q step %d", ErrNoRecording, req.ReplayKey,
			req.Step)
	}
	message := steps[req.Step]
	message.Role = "assistant"
	return Response{Message: message, Model: "replay"}, nil
}
