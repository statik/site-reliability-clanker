package api

import (
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/chatops"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/signin"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// pathPart is a part of a route pattern, such as {id}.
var pathPart = regexp.MustCompile(`\{[a-z_]+\}`)

// sendWith sends a request with the authorization header to the site and returns the
// status and the body of the answer.
func sendWith(t *testing.T, url, method, path, authorization string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, url+path, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", authorization)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}

// expectOutOfScope fails the test unless the request with the token is refused for its
// scope.
func expectOutOfScope(t *testing.T, url, method, path, authorization string) {
	t.Helper()
	status, body := sendWith(t, url, method, path, authorization)
	if status != http.StatusForbidden || !strings.Contains(body, "has the scope mcp: it works "+
		"only on the MCP server at /mcp") {
		t.Errorf("%s %s with a token of scope mcp: %d %s, want 403 for its scope", method, path,
			status, body)
	}
}

// scopePaths are paths outside the API that a token of scope mcp must not pass either: git,
// the stream of events, the open paths of the gate, the pages and paths near /mcp.
var scopePaths = []string{
	"GET /api/v1/events/stream",
	"GET /git/" + orchestrator.PlatformRepo + ".git/info/refs?service=git-upload-pack",
	"POST /git/" + orchestrator.PlatformRepo + ".git/git-upload-pack",
	"GET /git/" + orchestrator.PlatformRepo + ".git/info/refs?service=git-receive-pack",
	"POST /git/" + orchestrator.PlatformRepo + ".git/git-receive-pack",
	"GET /healthz", "GET /auth/login", "POST /runner/v1/job", "POST " + CollectorPath,
	"POST " + chatops.SlackPath, "GET /", "GET /work/WI-0001", "POST /mcp/",
	"POST /mcp/tools", "POST /MCP", "POST /mcp/../api/v1/me", "POST /api/v1/mcp",
}

func TestATokenOfScopeMCPIsRefusedOnEveryRouteOfTheAPIAndOnGit(t *testing.T) {
	site := newMCPSite(t)
	_, secret := site.tokens.giveScope("alice@example.com", "assistant", signin.ScopeMCP)
	bearer := "Bearer " + secret
	patterns := 0
	for pattern := range (&Server{}).routeTable() {
		method, path, _ := strings.Cut(pattern, " ")
		expectOutOfScope(t, site.url, method, pathPart.ReplaceAllString(path, "x"), bearer)
		patterns++
	}
	for _, request := range scopePaths {
		method, path, _ := strings.Cut(request, " ")
		expectOutOfScope(t, site.url, method, path, bearer)
	}
	// git sends the token as the password of basic authentication.
	expectOutOfScope(t, site.url, http.MethodGet, "/git/"+orchestrator.PlatformRepo+
		".git/info/refs?service=git-upload-pack", "Basic "+basic("git", secret))
	refusals := eventsOf(t, site.orch, "token.refused")
	if want := patterns + len(scopePaths) + 1; len(refusals) != want {
		t.Fatalf("%d events token.refused, want one for each of the %d requests",
			len(refusals), want)
	}
}

func TestARefusalForTheScopeNamesTheTokenTheRouteAndTheScope(t *testing.T) {
	site := newMCPSite(t)
	token, secret := site.tokens.giveScope("alice@example.com", "assistant", signin.ScopeMCP)
	status, body := sendWith(t, site.url, http.MethodPost, "/api/v1/work-items/WI-0001/decision",
		"Bearer "+secret)
	if status != http.StatusForbidden || !strings.Contains(body, `the token \"assistant\" has `+
		`the scope mcp`) || !strings.Contains(body, "POST /api/v1/work-items/WI-0001/decision") ||
		!strings.Contains(body, "make a token for git and scripts") {
		t.Fatalf("the decision with a token of scope mcp: %d %s", status, body)
	}
	e := lastCall(t, site.orch, "token.refused")
	want := map[string]any{"token": float64(token.Number), "name": "assistant",
		"kind": signin.KindPersonal, "scope": signin.ScopeMCP, "email": "alice@example.com",
		"route": "POST /api/v1/work-items/WI-0001/decision"}
	for name, value := range want {
		if e.Data[name] != value {
			t.Errorf("the refusal has %s = %v, want %v (%+v)", name, e.Data[name], value, e.Data)
		}
	}
	if e.Actor != "alice" || !strings.Contains(e.Summary, "Alice Ng") {
		t.Errorf("the refusal names %q: %s", e.Actor, e.Summary)
	}
}

func TestATokenOfScopeMCPWorksOnTheMCPServerAndItsToolsCallTheRoutes(t *testing.T) {
	site := newMCPSite(t)
	_, secret := site.tokens.giveScope("alice@example.com", "assistant", signin.ScopeMCP)
	for _, version := range mcpVersions {
		session := site.connectAs(t, secret, version)
		expectReadServer(t, session)
		// The tool calls the route of a run, which needs the role of the person.
		wi := workItemOf(t, toolData(t, session, "run_runbook", map[string]any{
			"pack": "paperboat", "name": "db-backup", "env": "local"}))
		if wi.State != orchestrator.StateAwaitingApproval {
			t.Errorf("%s: the run through MCP is %s", version, wi.State)
		}
	}
	if events := eventsOf(t, site.orch, "token.refused"); len(events) != 0 {
		t.Errorf("the work through MCP recorded refusals: %+v", events)
	}
}

func TestATokenOfScopeAPIWorksOnTheAPIAndOnTheMCPServer(t *testing.T) {
	site := newMCPSite(t)
	_, secret := site.tokens.give("alice@example.com", "laptop")
	if status, body := sendWith(t, site.url, http.MethodGet, "/api/v1/me", "Bearer "+secret); status !=
		http.StatusOK || !strings.Contains(body, `"name":"alice"`) {
		t.Errorf("GET /api/v1/me with a token of scope api: %d %s", status, body)
	}
	toolData(t, site.connectAs(t, secret, mcpVersions[0]), "verify_audit_chain", nil)
}

func TestATokenOfAnotherScopeIsRefusedOnTheAPI(t *testing.T) {
	site := newMCPSite(t)
	_, secret := site.tokens.giveScope("alice@example.com", "laptop", "admin")
	status, body := sendWith(t, site.url, http.MethodGet, "/api/v1/me", "Bearer "+secret)
	if status != http.StatusForbidden || !strings.Contains(body, "has the scope admin") {
		t.Errorf("GET /api/v1/me with a token of scope admin: %d %s", status, body)
	}
}

// brokenTokens is a token store that cannot read the token of a request.
type brokenTokens struct {
	fakeTokens
}

func (*brokenTokens) RequestToken(*http.Request) (signin.Token, error) {
	return signin.Token{}, errors.New("the database does not answer")
}

func TestTheGateRefusesARequestWhenItCannotReadTheScopeOfItsToken(t *testing.T) {
	server := &Server{Forge: forge.New(storetest.Open(t)), Tokens: &brokenTokens{},
		Identify: func(*http.Request) (orchestrator.User, error) {
			return orchestrator.User{Name: "alice", Role: "admin"}, nil
		},
		SignIn: http.NotFoundHandler()}
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	url := httptestServer(t, handler)
	status, body := sendWith(t, url, http.MethodGet, "/api/v1/auth", "Bearer some-secret")
	if status != http.StatusInternalServerError || !strings.Contains(body,
		"check the scope of the token: the database does not answer") {
		t.Errorf("a request whose token cannot be read: %d %s", status, body)
	}
}
