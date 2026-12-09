// Package gcpauthtest is a stand-in for the sign-in of Google on this machine: the OAuth
// endpoints of an installed app (auth, token, revoke) and projects.search of Cloud Resource
// Manager v3. It checks what Google checks for the sign-in of S.R.C.: the client, the
// loopback redirect, the PKCE verifier against the S256 challenge, the scopes, and the
// refresh tokens that were not revoked. Its tokens start with TokenPrefix, so that a check
// can prove that no page, log or output shows one.
package gcpauthtest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
)

// TokenPrefix starts each secret that the stand-in gives: tokens, codes and the client
// secret.
const TokenPrefix = "gcpauthtest-"

// The client and the person of the stand-in.
const (
	ClientID     = "000000000000-standin.apps.googleusercontent.com"
	ClientSecret = TokenPrefix + "client-secret"
	Email        = "person@example.com"
)

// pageSize is the number of projects in one page of projects.search.
const pageSize = 2

// Server is the stand-in.
type Server struct {
	URL string
	// Projects are the projects that the person can see.
	Projects []gcpauth.Project

	server   *http.Server
	listener net.Listener

	mu sync.Mutex
	// lifetime is how long an access token lasts.
	lifetime time.Duration
	// withheld is a scope that the person does not grant.
	withheld string
	// rotate makes each refresh give a new refresh token too.
	rotate  bool
	next    int
	codes   map[string]grant
	refresh map[string]bool
	access  map[string]time.Time
	calls   []string
	agents  []string
}

// grant is an authorization code with what it was given for.
type grant struct {
	challenge string
	redirect  string
	scope     string
}

// Start serves the stand-in on address, such as 127.0.0.1:0.
func Start(address string) (*Server, error) { return StartWith(address, nil) }

// StartWith serves the stand-in on address, and sends each request that it does not answer
// to others, such as a stand-in for the other Google APIs. Nil others answers 404.
func StartWith(address string, others http.Handler) (*Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	s := &Server{URL: "http://" + listener.Addr().String(), listener: listener,
		lifetime: time.Hour, codes: map[string]grant{}, refresh: map[string]bool{},
		access: map[string]time.Time{},
		Projects: []gcpauth.Project{{ID: "alpha-project", Name: "Alpha"},
			{ID: "beta-project", Name: "Beta"}, {ID: "gamma-project", Name: "Gamma"}}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /o/oauth2/auth", s.authorize)
	mux.HandleFunc("POST /token", s.token)
	mux.HandleFunc("POST /revoke", s.revoke)
	mux.HandleFunc("GET /v3/projects:search", s.search)
	if others != nil {
		mux.Handle("/", others)
	}
	s.server = &http.Server{Handler: s.record(mux), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.server.Serve(listener) }()
	return s, nil
}

// New starts the stand-in for a test and stops it at the end of the test.
func New(t testing.TB) *Server {
	t.Helper()
	s, err := Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// Close stops the stand-in.
func (s *Server) Close() { _ = s.server.Close() }

// WriteClient writes the OAuth client of the stand-in into dir as the Google Cloud console
// gives it for a Desktop app, with mode 0600.
func (s *Server) WriteClient(dir string) error {
	data, err := json.Marshal(map[string]any{"installed": map[string]any{
		"client_id": ClientID, "client_secret": ClientSecret, "project_id": "standin",
		"auth_uri": s.URL + "/o/oauth2/auth", "token_uri": s.URL + "/token",
		"redirect_uris": []string{"http://localhost"}}})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, gcpauth.ClientFile), data, 0o600)
}

// SetLifetime sets how long the next access tokens last.
func (s *Server) SetLifetime(lifetime time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lifetime = lifetime
}

// Withhold makes the person not grant a scope at the next sign-in.
func (s *Server) Withhold(scope string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withheld = scope
}

// RotateRefresh makes each refresh give a new refresh token too, as an OAuth server may.
func (s *Server) RotateRefresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rotate = true
}

// RevokeAll ends every refresh token, as when the person removes the access of S.R.C. from
// the account.
func (s *Server) RevokeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token := range s.refresh {
		s.refresh[token] = false
	}
	s.access = map[string]time.Time{}
}

// Calls returns the calls that the stand-in answered, such as "token refresh_token".
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Agents returns the User-Agent of each request of the program: not of the page of the
// sign-in, which the browser opens.
func (s *Server) Agents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents)
}

// Browse does what the browser of the person does with the page of the sign-in: it opens
// the page, which approves at once, and follows the redirect to the loopback address.
func Browse(address string) error {
	response, err := http.Get(address)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the loopback address answered HTTP %d", response.StatusCode)
	}
	return nil
}

func (s *Server) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/o/oauth2/auth" {
			s.mu.Lock()
			s.agents = append(s.agents, r.Header.Get("User-Agent"))
			s.mu.Unlock()
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) call(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, name)
}

// secret returns a new secret of a kind. The caller holds the lock.
func (s *Server) secret(kind string) string {
	s.next++
	return TokenPrefix + kind + "-" + strconv.Itoa(s.next)
}

// authorize is the page of the sign-in. The person approves at once: it redirects to the
// loopback address with a code, or with the error of a request that Google refuses.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	s.call("auth")
	query := r.URL.Query()
	redirect := query.Get("redirect_uri")
	if problem := checkAuthorize(query); problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	code := s.secret("code")
	scope := query.Get("scope")
	if s.withheld != "" {
		scope = strings.Join(slices.DeleteFunc(strings.Fields(scope),
			func(granted string) bool { return granted == s.withheld }), " ")
	}
	s.codes[code] = grant{challenge: query.Get("code_challenge"), redirect: redirect,
		scope: scope}
	s.mu.Unlock()
	back := url.Values{"code": {code}, "state": {query.Get("state")}, "scope": {scope}}
	http.Redirect(w, r, redirect+"?"+back.Encode(), http.StatusFound)
}

// checkAuthorize returns why Google would refuse a request of the sign-in, or "".
func checkAuthorize(query url.Values) string {
	switch {
	case query.Get("client_id") != ClientID:
		return "invalid_client"
	case query.Get("response_type") != "code":
		return "unsupported_response_type"
	case !loopback(query.Get("redirect_uri")):
		return "redirect_uri_mismatch: an installed app redirects to http://127.0.0.1:<port>"
	case query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "":
		return "invalid_request: the sign-in needs a PKCE challenge with S256"
	case query.Get("state") == "":
		return "invalid_request: no state"
	}
	return missingScope(query.Get("scope"))
}

// missingScope returns why the scopes of a sign-in are not those of S.R.C., or "".
func missingScope(scope string) string {
	scopes := strings.Fields(scope)
	for _, needed := range gcpauth.Scopes {
		if !slices.Contains(scopes, needed) {
			return "invalid_scope: " + needed + " is missing"
		}
	}
	return ""
}

// loopback reports whether a redirect goes to a port of 127.0.0.1 over http.
func loopback(redirect string) bool {
	parsed, err := url.Parse(redirect)
	return err == nil && parsed.Scheme == "http" && parsed.Hostname() == "127.0.0.1" &&
		parsed.Port() != ""
}

// token is the token endpoint: the code with its verifier, or a refresh token.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	kind := r.PostForm.Get("grant_type")
	s.call("token " + kind)
	if r.PostForm.Get("client_id") != ClientID || r.PostForm.Get("client_secret") != ClientSecret {
		refuse(w, http.StatusUnauthorized, "invalid_client", "the client is not known")
		return
	}
	switch kind {
	case "authorization_code":
		s.exchange(w, r.PostForm)
	case "refresh_token":
		s.renew(w, r.PostForm.Get("refresh_token"))
	default:
		refuse(w, http.StatusBadRequest, "unsupported_grant_type", kind)
	}
}

func (s *Server) exchange(w http.ResponseWriter, form url.Values) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code := form.Get("code")
	given, found := s.codes[code]
	delete(s.codes, code)
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	switch {
	case !found:
		refuse(w, http.StatusBadRequest, "invalid_grant", "the code is not known or was used")
		return
	case form.Get("redirect_uri") != given.redirect:
		refuse(w, http.StatusBadRequest, "redirect_uri_mismatch", "another redirect")
		return
	case base64.RawURLEncoding.EncodeToString(sum[:]) != given.challenge:
		refuse(w, http.StatusBadRequest, "invalid_grant", "the code_verifier does not match "+
			"the code_challenge")
		return
	}
	refresh := s.secret("refresh")
	s.refresh[refresh] = true
	answer := s.issue()
	answer["refresh_token"] = refresh
	answer["scope"] = given.scope
	answer["id_token"] = s.idToken()
	writeJSON(w, http.StatusOK, answer)
}

func (s *Server) renew(w http.ResponseWriter, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.refresh[refresh] {
		refuse(w, http.StatusBadRequest, "invalid_grant", "Token has been expired or revoked.")
		return
	}
	answer := s.issue()
	answer["scope"] = strings.Join(gcpauth.Scopes, " ")
	if s.rotate {
		next := s.secret("refresh")
		s.refresh[next] = true
		answer["refresh_token"] = next
	}
	writeJSON(w, http.StatusOK, answer)
}

// issue makes an access token. The caller holds the lock.
func (s *Server) issue() map[string]any {
	access := s.secret("access")
	s.access[access] = time.Now().Add(s.lifetime)
	return map[string]any{"access_token": access, "token_type": "Bearer",
		"expires_in": int(s.lifetime.Seconds())}
}

// idToken is an ID token of the person for the client. The stand-in does not sign it: the
// sign-in reads it from the token endpoint and checks no signature.
func (s *Server) idToken() string {
	encode := func(value any) string {
		data, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return encode(map[string]string{"alg": "none"}) + "." + encode(map[string]any{
		"iss": s.URL, "aud": ClientID, "sub": "1", "email": Email,
		"email_verified": true}) + ".standin"
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	s.call("revoke")
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	token := r.PostForm.Get("token")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refresh[token] {
		s.refresh[token] = false
		s.access = map[string]time.Time{}
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	refuse(w, http.StatusBadRequest, "invalid_token", "Token expired or revoked")
}

// search is projects.search of Cloud Resource Manager v3, in pages of two projects.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	s.call("projects.search")
	if !s.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{
			"code": 401, "status": "UNAUTHENTICATED",
			"message": "Request had invalid authentication credentials."}})
		return
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
	end := min(start+pageSize, len(s.Projects))
	page := []map[string]string{}
	for _, project := range s.Projects[min(start, end):end] {
		page = append(page, map[string]string{"name": "projects/0", "projectId": project.ID,
			"displayName": project.Name, "state": "ACTIVE"})
	}
	answer := map[string]any{"projects": page}
	if end < len(s.Projects) {
		answer["nextPageToken"] = strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, answer)
}

// authorized reports whether a request carries an access token that is valid now.
func (s *Server) authorized(r *http.Request) bool {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	expires, known := s.access[token]
	return found && known && time.Now().Before(expires)
}

func refuse(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
