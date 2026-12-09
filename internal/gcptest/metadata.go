package gcptest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Metadata stands in for the metadata server of Compute Engine. Like the real one, it answers
// only a request with the header Metadata-Flavor: Google, and names itself with the same
// header.
type Metadata struct {
	// Values are the values by path below /computeMetadata/v1/, such as "project/project-id".
	Values map[string]string
	// Token is the access token of the default service account. Empty means that the
	// instance has no service account: the token and the email answer 404.
	Token string
	// ExpiresIn is the lifetime of the token in seconds, 3600 when 0.
	ExpiresIn int
	// Flaky is how many calls answer 503 before the server answers.
	Flaky int
	// TokenStatus, when it is not 0, is the status that each read of the token answers.
	TokenStatus int
	// IDToken, when set, gives the ID token of the default service account for an audience,
	// as the metadata server of a Cloud Run task gives it to the task: a test signs it with a
	// Signer. Without it the path of ID tokens answers 404. A read with no audience answers
	// 400, as Google's answers.
	IDToken func(audience string) string

	mu    sync.Mutex
	calls []string
}

// StartMetadata serves m for the time of the test and returns its root, to give to the
// reader of the metadata server as its URL.
func StartMetadata(t testing.TB, m *Metadata) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(server.Close)
	return server.URL + "/computeMetadata/v1/"
}

// Calls returns the paths that were read, in order, each with its query when it has one.
func (m *Metadata) Calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.calls...)
}

func (m *Metadata) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, isMetadata := strings.CutPrefix(r.URL.Path, "/computeMetadata/v1/")
	if r.Header.Get("Metadata-Flavor") != "Google" || !isMetadata {
		http.Error(w, "Missing Metadata-Flavor:Google header.", http.StatusForbidden)
		return
	}
	call := key
	if r.URL.RawQuery != "" {
		call += "?" + r.URL.RawQuery
	}
	m.calls = append(m.calls, call)
	w.Header().Set("Metadata-Flavor", "Google")
	if m.Flaky > 0 {
		m.Flaky--
		http.Error(w, "backend error", http.StatusServiceUnavailable)
		return
	}
	switch key {
	case "instance/service-accounts/default/token":
		m.serveToken(w)
	case "instance/service-accounts/default/email":
		m.serveValue(w, key, m.Token != "")
	case "instance/service-accounts/default/identity":
		m.serveIdentity(w, r.URL.Query().Get("audience"))
	default:
		m.serveValue(w, key, true)
	}
}

func (m *Metadata) serveValue(w http.ResponseWriter, key string, allowed bool) {
	value, found := m.Values[key]
	if !found || !allowed {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, value+"\n")
}

func (m *Metadata) serveIdentity(w http.ResponseWriter, audience string) {
	switch {
	case m.IDToken == nil:
		http.Error(w, "no service account", http.StatusNotFound)
	case audience == "":
		http.Error(w, "non-empty audience parameter required", http.StatusBadRequest)
	default:
		_, _ = io.WriteString(w, m.IDToken(audience))
	}
}

func (m *Metadata) serveToken(w http.ResponseWriter) {
	if m.TokenStatus != 0 {
		http.Error(w, "token refused", m.TokenStatus)
		return
	}
	if m.Token == "" {
		http.Error(w, "no service account", http.StatusNotFound)
		return
	}
	expires := m.ExpiresIn
	if expires == 0 {
		expires = 3600
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": m.Token,
		"expires_in": expires, "token_type": "Bearer"})
}
