package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/signin"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// fakeTokens are the tokens of a test: a secret for each token, with no hash.
type fakeTokens struct {
	mu       sync.Mutex
	next     int64
	bySecret map[string]signin.Token
}

func (f *fakeTokens) MakeToken(*http.Request, string, string, int) (signin.Token, string,
	error) {
	return signin.Token{}, "", signin.ErrNeedsBrowser
}

func (f *fakeTokens) Tokens(context.Context, string) ([]signin.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tokens := []signin.Token{}
	for _, t := range f.bySecret {
		tokens = append(tokens, t)
	}
	return tokens, nil
}

func (f *fakeTokens) RevokeToken(_ context.Context, number int64, _ string) (signin.Token,
	error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for secret, t := range f.bySecret {
		if t.Number == number {
			delete(f.bySecret, secret)
			return t, nil
		}
	}
	return signin.Token{}, signin.ErrNoToken
}

func (f *fakeTokens) TokenOf(_ context.Context, secret string) (signin.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.bySecret[secret]
	if !ok {
		return signin.Token{}, signin.ErrNoSession
	}
	return t, nil
}

// RequestToken reads the secret of a request as the sign-in does: a bearer token, or the
// password of basic authentication.
func (f *fakeTokens) RequestToken(r *http.Request) (signin.Token, error) {
	secret, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found {
		_, password, ok := r.BasicAuth()
		if !ok {
			return signin.Token{}, signin.ErrNoSession
		}
		secret = password
	}
	return f.TokenOf(r.Context(), secret)
}

// give makes a token of scope api of the person with this email and returns its secret.
func (f *fakeTokens) give(email, name string) (signin.Token, string) {
	return f.giveScope(email, name, signin.ScopeAPI)
}

// giveScope makes a token of a scope of the person with this email and returns its secret.
func (f *fakeTokens) giveScope(email, name, scope string) (signin.Token, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	secret := "secret-" + name + "-" + scope + "-" + email
	t := signin.Token{Number: f.next, Name: name, Kind: signin.KindPersonal, Scope: scope,
		Email: email, Created: "2026-11-21T00:00:00.000Z", Expires: "2099-01-01T00:00:00.000Z"}
	f.bySecret[secret] = t
	return t, secret
}

// mcpSite is a control plane with a sign-in, served over HTTP, whose users are carol
// (admin), alice and bob (approvers) and dave (viewer). The local environment has its
// targets, the agent replays, and each job fails on the runner of the test.
type mcpSite struct {
	url    string
	orch   *orchestrator.Orchestrator
	tokens *fakeTokens
}

// newMCPSite starts a control plane with a sign-in and the runbooks of this repository.
func newMCPSite(t *testing.T) *mcpSite {
	t.Helper()
	db := storetest.Open(t)
	f := forge.New(db)
	if err := f.Seed(orchestrator.RunbooksRepo, packtest.Runbooks(t), "Seed runbooks"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('carol', 'Carol Reyes', 'admin', 'carol@example.com'),
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('bob', 'Bob Okafor', 'approver', 'bob@example.com'),
		('dave', 'Dave Lindqvist', 'viewer', 'dave@example.com')`); err != nil {
		t.Fatal(err)
	}
	clock := fixedClock{runbooksNow}
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := broker.New(db, clock, key, emptyIssuer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(db, "local", pack.TargetsLayer,
		map[string]any{pack.TargetsOutput: map[string]any{"application": "shop",
			"data": "shop-data"}}, store.FormatTime(runbooksNow)); err != nil {
		t.Fatal(err)
	}
	log := audit.New(db, clock)
	orch := &orchestrator.Orchestrator{DB: db, Audit: log, Forge: f, Broker: b, Clock: clock,
		App: packtest.Example(t), Runners: failingRunner{},
		Envs: map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: "local"}}}
	site := &mcpSite{orch: orch, tokens: &fakeTokens{bySecret: map[string]signin.Token{}}}
	a := &agent.Agent{DB: db, Audit: log, Orch: orch, Forge: f, Clock: clock,
		LLM: agent.Replay{}, App: orch.App}
	server := &Server{Forge: f, Orch: orch, Audit: log, Broker: b, Agent: a, Version: "v9.9.9",
		PublicURL: "https://clanker.example", Tokens: site.tokens,
		SignIn: http.NotFoundHandler(), Identify: site.identify}
	t.Cleanup(server.WaitForBackground)
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	site.url = httpServer.URL
	return site
}

// identify is the sign-in of the site: the bearer token of a request names the person.
func (s *mcpSite) identify(r *http.Request) (orchestrator.User, error) {
	secret, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found {
		return orchestrator.User{}, ErrNotSignedIn
	}
	token, err := s.tokens.TokenOf(r.Context(), secret)
	if err != nil {
		return orchestrator.User{}, ErrNotSignedIn
	}
	return s.orch.GetUserByEmail(token.Email)
}

// headers is a transport that adds headers to each request.
type headers struct {
	values http.Header
}

func (h headers) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for name, values := range h.values {
		r.Header[name] = values
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connect connects a client to the MCP server of url with the headers, in a protocol
// revision.
func connect(t *testing.T, url string, header http.Header, version string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.2.3"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: url + MCPPath, HTTPClient: &http.Client{Transport: headers{header}}},
		&mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("connect to %s with protocol %s: %v", url, version, err)
	}
	t.Cleanup(func() { _ = session.Close() })
	if got := session.InitializeResult(); got == nil || got.ProtocolVersion != version {
		t.Fatalf("the client speaks %+v with the server, want the revision %s", got, version)
	}
	return session
}

// connectAs connects a client with the bearer token secret.
func (s *mcpSite) connectAs(t *testing.T, secret, version string) *mcp.ClientSession {
	t.Helper()
	return connect(t, s.url, http.Header{"Authorization": {"Bearer " + secret}}, version)
}

// callTool calls a tool and fails the test on an error of the protocol.
func callTool(t *testing.T, session *mcp.ClientSession, name string,
	arguments map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name,
		Arguments: arguments})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return result
}

// resultText returns the text of the one content of a result.
func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) != 1 {
		t.Fatalf("the result has %d contents, want 1", len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the content is a %T, want text", result.Content[0])
	}
	return text.Text
}

// unwrap returns the JSON inside the tags of the data of a text, decoded.
func unwrap(t *testing.T, text string) any {
	t.Helper()
	body, found := strings.CutPrefix(text, mcpDataNote+"\n<untrusted-data>\n")
	body, closed := strings.CutSuffix(body, "\n</untrusted-data>")
	if !found || !closed || strings.Contains(body, "untrusted-data>") {
		t.Fatalf("the text is not data inside one pair of tags:\n%s", text)
	}
	var value any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("the data is not JSON: %v\n%s", err, body)
	}
	return value
}

// toolData calls a tool that must answer, and returns its data.
func toolData(t *testing.T, session *mcp.ClientSession, name string,
	arguments map[string]any) any {
	t.Helper()
	result := callTool(t, session, name, arguments)
	if result.IsError {
		t.Fatalf("%s refused: %s", name, resultText(t, result))
	}
	if result.StructuredContent != nil {
		t.Errorf("%s has structured content, which a client can show without the tags", name)
	}
	return unwrap(t, resultText(t, result))
}

// toolRefusal calls a tool that must refuse, and returns the text of the refusal.
func toolRefusal(t *testing.T, session *mcp.ClientSession, name string,
	arguments map[string]any) string {
	t.Helper()
	result := callTool(t, session, name, arguments)
	if !result.IsError {
		t.Fatalf("%s answered %s, want a refusal", name, resultText(t, result))
	}
	return resultText(t, result)
}

// lastCall returns the newest audit event of a type.
func lastCall(t *testing.T, orch *orchestrator.Orchestrator, eventType string) audit.Event {
	t.Helper()
	events, err := orch.Audit.Query(audit.Filter{Types: []string{eventType}, Descending: true,
		Limit: 1})
	if err != nil || len(events) == 0 {
		t.Fatalf("no event %s: %v", eventType, err)
	}
	return events[0]
}

// post sends one JSON-RPC message to the MCP path and returns the answer.
func post(t *testing.T, url string, header http.Header, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, url+MCPPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

// httptestServer serves a handler over HTTP for the test and returns its address.
func httptestServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}
