package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/statik/site-reliability-clanker/internal/api"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/signin"
)

// outOfScope is the text of the refusal of a token of scope mcp outside the MCP server.
const outOfScope = "has the scope mcp: it works only on the MCP server at /mcp"

// bearer is a transport that sends a token as a bearer token.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// callMCP connects an MCP client with the token and calls a tool that reads the audit log.
func (s tokenSite) callMCP(secret string) error {
	client := mcp.NewClient(&mcp.Implementation{Name: "scope-test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: s.url + api.MCPPath, HTTPClient: &http.Client{Transport: bearer(secret)}},
		nil)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "verify_audit_chain"})
	if err != nil {
		return err
	}
	if result.IsError {
		return fmt.Errorf("the tool refused: %+v", result.Content)
	}
	return nil
}

// git runs git in dir and returns its output and whether it succeeded.
func git(t *testing.T, dir string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=Someone",
		"GIT_AUTHOR_EMAIL=someone@example.com", "GIT_COMMITTER_NAME=Someone",
		"GIT_COMMITTER_EMAIL=someone@example.com")
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// remote is the address of the platform repository with a token as the password.
func (s tokenSite) remote(secret string) string {
	address, _ := url.Parse(s.url + "/git/" + orchestrator.PlatformRepo + ".git")
	address.User = url.UserPassword("git", secret)
	return address.String()
}

// expectGitRefusal clones and pushes with a token of scope mcp, which git must refuse with
// the reason. A clone with a token of scope api gives the checkout of the push.
func (s tokenSite) expectGitRefusal(t *testing.T, mcpSecret, apiSecret string) {
	t.Helper()
	work := t.TempDir()
	if out, ok := git(t, work, "clone", s.remote(mcpSecret), "refused"); ok ||
		!strings.Contains(out, outOfScope) {
		t.Errorf("a clone with a token of scope mcp: %v\n%s", ok, out)
	}
	if out, ok := git(t, work, "clone", s.remote(apiSecret), "checkout"); !ok {
		t.Fatalf("a clone with a token of scope api: %s", out)
	}
	checkout := filepath.Join(work, "checkout")
	if out, ok := git(t, checkout, "switch", "-c", "propose/more"); !ok {
		t.Fatal(out)
	}
	if out, ok := git(t, checkout, "commit", "--allow-empty", "-m", "More"); !ok {
		t.Fatal(out)
	}
	if out, ok := git(t, checkout, "push", s.remote(mcpSecret), "propose/more"); ok ||
		!strings.Contains(out, outOfScope) {
		t.Errorf("a push with a token of scope mcp: %v\n%s", ok, out)
	}
}

// expectRefusals checks that the audit log has a refusal of the token of scope mcp for
// each route, with alice as the actor.
func expectRefusals(t *testing.T, log *audit.Log, token signin.Token, routes ...string) {
	t.Helper()
	events, err := log.Query(audit.Filter{Types: []string{"token.refused"}})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range events {
		if e.Actor != "alice@example.com" || e.Data["scope"] != signin.ScopeMCP ||
			e.Data["token"] != float64(token.Number) {
			t.Errorf("a refusal of the token: %s %+v", e.Actor, e.Data)
		}
		seen[fmt.Sprint(e.Data["route"])] = true
	}
	for _, route := range routes {
		if !seen[route] {
			t.Errorf("no refusal of %s in %v", route, seen)
		}
	}
}

func TestATokenOfScopeMCPWorksOnlyOnTheMCPServer(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	s := newTokenSite(t)
	alice := s.browser(t, "alice@example.com")
	assistant := s.makeToken(t, alice, "claude-code", signin.ScopeMCP)
	laptop := s.makeToken(t, alice, "laptop", signin.ScopeAPI)
	program := &http.Client{}
	for _, secret := range []string{assistant.Secret, laptop.Secret} {
		if err := s.callMCP(secret); err != nil {
			t.Errorf("a call through MCP: %v", err)
		}
	}
	s.expect(t, program, "GET /api/v1/me", assistant.Secret, http.StatusForbidden, outOfScope)
	s.expect(t, program, `POST /api/v1/work-items/WI-0001/decision {"decision":"approve"}`,
		assistant.Secret, http.StatusForbidden, outOfScope)
	s.expect(t, program, "GET /api/v1/me", laptop.Secret, http.StatusOK, "alice@example.com")
	s.expectGitRefusal(t, assistant.Secret, laptop.Secret)
	expectRefusals(t, s.log, assistant.Token, "GET /api/v1/me",
		"POST /api/v1/work-items/WI-0001/decision",
		"GET /git/"+orchestrator.PlatformRepo+".git/info/refs")

	// The scope of a token never changes: a person makes a new token instead.
	path := fmt.Sprintf("/api/v1/tokens/%d", assistant.Token.Number)
	for _, method := range []string{http.MethodPatch, http.MethodPut, http.MethodPost} {
		s.expect(t, alice, method+" "+path+` {"scope":"api"}`, "", http.StatusMethodNotAllowed,
			"")
	}
	s.expect(t, alice, "GET /api/v1/tokens", "", http.StatusOK,
		`"name":"claude-code","kind":"personal","scope":"mcp"`)
	s.expect(t, program, "GET /api/v1/me", assistant.Secret, http.StatusForbidden, outOfScope)

	// A revoked token is refused on the MCP server and on the API.
	for _, made := range []madeToken{assistant, laptop} {
		s.expect(t, alice, fmt.Sprintf("DELETE /api/v1/tokens/%d", made.Token.Number), "",
			http.StatusOK, `"scope":"`+made.Token.Scope+`"`)
		if err := s.callMCP(made.Secret); err == nil {
			t.Errorf("the revoked token %q works on the MCP server", made.Token.Name)
		}
		s.expect(t, program, "GET /api/v1/me", made.Secret, http.StatusUnauthorized,
			"not signed in")
	}
}

func TestTheRecordOfANewTokenHasItsScope(t *testing.T) {
	s := newTokenSite(t)
	made := s.makeToken(t, s.browser(t, "alice@example.com"), "claude-code", signin.ScopeMCP)
	events, err := s.log.Query(audit.Filter{Types: []string{"token.made"}})
	if err != nil || len(events) != 1 || events[0].Data["scope"] != signin.ScopeMCP ||
		!strings.Contains(events[0].Summary, "of scope mcp") ||
		strings.Contains(fmt.Sprint(events[0]), made.Secret) {
		t.Fatalf("the record of the new token: %+v, %v", events, err)
	}
}
