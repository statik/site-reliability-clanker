package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

const vertexAnswer = `{"model":"google/gemini-3.1-pro-preview","choices":[{"message":
	{"role":"assistant","content":"{\"ok\":true}"}}],
	"usage":{"prompt_tokens":100000,"completion_tokens":100000}}`

// fakeVertex is a stand-in for the OpenAI-compatible route of Vertex AI. It accepts one
// bearer token and answers 401 to any other.
type fakeVertex struct {
	mu       sync.Mutex
	valid    string
	statuses []int
	seen     []string
	bodies   []string
	paths    []string
}

func (f *fakeVertex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, r.Header.Get("Authorization"))
	f.bodies = append(f.bodies, string(raw))
	f.paths = append(f.paths, r.URL.Path)
	if len(f.statuses) > 0 {
		status := f.statuses[0]
		f.statuses = f.statuses[1:]
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"scripted"}}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.valid {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"token expired"}}`)
		return
	}
	_, _ = io.WriteString(w, vertexAnswer)
}

// vertexClient returns a client for the fake, with a source that gives the tokens in order.
func vertexClient(t *testing.T, fake *fakeVertex, location string,
	tokens ...string) (*Chat, *int) {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	calls := 0
	client := NewVertex("a-project", location, func(context.Context) (string, error) {
		token := tokens[min(calls, len(tokens)-1)]
		calls++
		return token, nil
	})
	client.BaseURL = server.URL + "/v1/projects/a-project/locations/" + location +
		"/endpoints/openapi"
	client.backoff = time.Millisecond
	return client, &calls
}

func TestVertexCallsTheChatRouteWithTheTokenAndTheJSONFormat(t *testing.T) {
	fake := &fakeVertex{valid: "tok-1"}
	client, _ := vertexClient(t, fake, "global", "tok-1")
	req := oneMessage("gemini-3.1-pro-preview")
	req.JSON = true
	resp, err := client.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if client.Mode() != "vertex" || fake.paths[0] !=
		"/v1/projects/a-project/locations/global/endpoints/openapi/chat/completions" {
		t.Errorf("mode %q, path %q", client.Mode(), fake.paths[0])
	}
	if fake.seen[0] != "Bearer tok-1" {
		t.Errorf("authorization %q", fake.seen[0])
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(fake.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	format, _ := body["response_format"].(map[string]any)
	if body["model"] != "google/gemini-3.1-pro-preview" || format["type"] != "json_object" ||
		body["max_tokens"] != float64(vertexMaxTokens) {
		t.Errorf("body %s", fake.bodies[0])
	}
	if resp.Message.Content != `{"ok":true}` || resp.PromptTokens != 100_000 {
		t.Errorf("response %+v", resp)
	}
}

func TestVertexSendsNoJSONFormatWithTools(t *testing.T) {
	fake := &fakeVertex{valid: "tok"}
	client, _ := vertexClient(t, fake, "global", "tok")
	req := oneMessage("gemini-3.1-pro-preview")
	req.JSON = true
	req.Tools = []Tool{{Type: "function"}}
	if _, err := client.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fake.bodies[0], "response_format") {
		t.Errorf("a request with tools has a response format: %s", fake.bodies[0])
	}
	if _, err := client.Complete(context.Background(), oneMessage("m")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fake.bodies[1], "response_format") {
		t.Errorf("a request that did not ask for JSON has a response format: %s", fake.bodies[1])
	}
}

func TestVertexTakesANewTokenAfterA401AndTriesOnce(t *testing.T) {
	fake := &fakeVertex{valid: "tok-new"}
	client, sourceCalls := vertexClient(t, fake, "global", "tok-old", "tok-new")
	if _, err := client.Complete(context.Background(), oneMessage("gemini-3.5-flash")); err != nil {
		t.Fatal(err)
	}
	if *sourceCalls != 2 || len(fake.seen) != 2 || fake.seen[1] != "Bearer tok-new" {
		t.Errorf("source calls %d, requests %q", *sourceCalls, fake.seen)
	}
	always := &fakeVertex{valid: "never"}
	client, sourceCalls = vertexClient(t, always, "global", "tok-a")
	_, err := client.Complete(context.Background(), oneMessage("gemini-3.5-flash"))
	if err == nil || !strings.Contains(err.Error(), "401") || *sourceCalls != 2 ||
		len(always.seen) != 2 {
		t.Errorf("error %v, source calls %d, requests %d", err, *sourceCalls, len(always.seen))
	}
}

func TestVertexKeepsTheTokenUntilItIsOld(t *testing.T) {
	fake := &fakeVertex{valid: "tok"}
	client, sourceCalls := vertexClient(t, fake, "global", "tok")
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	client.auth.now = func() time.Time { return now }
	call := func() {
		t.Helper()
		if _, err := client.Complete(context.Background(), oneMessage("gemini-3.5-flash")); err != nil {
			t.Fatal(err)
		}
	}
	call()
	now = now.Add(vertexTokenLife - time.Minute)
	call()
	if *sourceCalls != 1 {
		t.Errorf("the token was read %d times before it was old", *sourceCalls)
	}
	now = now.Add(2 * time.Minute)
	call()
	if *sourceCalls != 2 {
		t.Errorf("the token was read %d times after it was old, want 2", *sourceCalls)
	}
}

func TestVertexNamesTheFixForAnUnknownModel(t *testing.T) {
	fake := &fakeVertex{valid: "tok", statuses: []int{http.StatusNotFound}}
	client, _ := vertexClient(t, fake, "global", "tok")
	_, err := client.Complete(context.Background(), oneMessage("gemini-3.6-flash"))
	for _, want := range []string{"Gemini on Vertex AI", "404", "gemini-3.6-flash",
		"not available in this project", "CLANKER_LLM_MODEL_<ROLE>"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v lacks %q", err, want)
		}
	}
}

func TestVertexTriesAgainAfterAThrottledAnswer(t *testing.T) {
	fake := &fakeVertex{valid: "tok", statuses: []int{http.StatusTooManyRequests,
		http.StatusServiceUnavailable}}
	client, _ := vertexClient(t, fake, "global", "tok")
	if _, err := client.Complete(context.Background(), oneMessage("gemini-3.5-flash")); err != nil {
		t.Fatal(err)
	}
	if len(fake.seen) != 3 {
		t.Errorf("%d requests, want 3", len(fake.seen))
	}
	fake = &fakeVertex{valid: "tok", statuses: []int{429, 429, 429, 429}}
	client, _ = vertexClient(t, fake, "global", "tok")
	_, err := client.Complete(context.Background(), oneMessage("gemini-3.5-flash"))
	if err == nil || !strings.Contains(err.Error(), "429") || len(fake.seen) != 1+vertexRetries {
		t.Errorf("error %v after %d requests", err, len(fake.seen))
	}
}

func TestVertexTokenErrorsNameTheRole(t *testing.T) {
	client := NewVertex("a-project", "global", func(context.Context) (string, error) {
		return "", errors.New("metadata server down")
	})
	_, err := client.Complete(context.Background(), oneMessage("gemini-3.5-flash"))
	if err == nil || !strings.Contains(err.Error(), "metadata server down") ||
		!strings.Contains(err.Error(), "aiplatform.endpoints.predict") {
		t.Errorf("error %v", err)
	}
	client = NewVertex("a-project", "global", func(context.Context) (string, error) {
		return "", nil
	})
	if _, err := client.Complete(context.Background(), oneMessage("m")); err == nil {
		t.Error("an empty token was accepted")
	}
}

func TestVertexBaseURLUsesTheHostOfTheLocation(t *testing.T) {
	cases := map[string]string{
		"global": "https://aiplatform.googleapis.com/v1/projects/p/locations/global/" +
			"endpoints/openapi",
		"us-central1": "https://us-central1-aiplatform.googleapis.com/v1/projects/p/" +
			"locations/us-central1/endpoints/openapi",
	}
	for location, want := range cases {
		if got := VertexBaseURL("p", location); got != want {
			t.Errorf("%s: %s, want %s", location, got, want)
		}
	}
}

func TestVertexCostIsTheListPrice(t *testing.T) {
	cases := []struct {
		model, location string
		prompt, answer  int
		want            float64
	}{
		{"gemini-3.1-pro-preview", "global", 100_000, 100_000, 1.4},
		{"gemini-3.1-pro-preview", "global", 1_000_000, 100_000, 5.8},
		{"google/gemini-3.1-pro-preview", "global", 300_000, 10_000, 1.38},
		{"gemini-3.5-flash-lite", "global", 1_000_000, 1_000_000, 2.8},
		{"gemini-3.5-flash", "us-central1", 1_000_000, 0, 1.65},
		{"gemini-9-unknown", "global", 1_000_000, 1_000_000, 0},
	}
	for _, tc := range cases {
		got := vertexCost(tc.model, tc.location, tc.prompt, tc.answer)
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("%s in %s: %v, want %v", tc.model, tc.location, got, tc.want)
		}
	}
	for _, model := range DefaultVertexModels() {
		if !HasVertexPrice(model) {
			t.Errorf("the default model %s has no price", model)
		}
	}
}

func TestTheDailyCapStopsVertexCalls(t *testing.T) {
	fake := &fakeVertex{valid: "tok"}
	client, _ := vertexClient(t, fake, "global", "tok")
	db := storetest.Open(t)
	a := &Agent{DB: db, Audit: audit.New(db, fixedClock{}), Clock: fixedClock{}, LLM: client,
		Models:         map[string]string{RoleAuthor: "gemini-3.1-pro-preview"},
		DailyBudgetUSD: 2.5}
	ask := func() error {
		_, err := a.complete(context.Background(), RoleAuthor, "WI-0001", oneMessage(""))
		return err
	}
	// Each call costs 1.4 USD at list price.
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	err := ask()
	if err == nil || !strings.Contains(err.Error(), "2.50 USD") {
		t.Errorf("the third call gave %v, want the budget error", err)
	}
	if len(fake.seen) != 2 {
		t.Errorf("%d calls reached the model, want 2", len(fake.seen))
	}
}
