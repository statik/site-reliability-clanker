package api

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// appRequest is a request that an application got: its path, its type and its fields.
type appRequest struct {
	method, path, contentType string
	fields                    map[string]string
}

// application is an application that answers each request with status and records it.
type application struct {
	status   int
	mu       sync.Mutex
	requests []appRequest
}

func (a *application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	fields := map[string]string{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(body, &fields)
	} else if form, err := url.ParseQuery(string(body)); err == nil {
		for name := range form {
			fields[name] = form.Get(name)
		}
	}
	a.mu.Lock()
	a.requests = append(a.requests, appRequest{r.Method, r.URL.Path,
		r.Header.Get("Content-Type"), fields})
	a.mu.Unlock()
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(`{"session_token":"a-session-of-the-test"}`))
}

// got returns the requests that the application got.
func (a *application) got() []appRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]appRequest{}, a.requests...)
}

// withSignIn returns the handler of withPacks with the pack name installed at the address
// address (none when empty), and a maker of generated values that marks each value with
// the pack and the input.
func withSignIn(t *testing.T, name, address string) (http.Handler, *orchestrator.Orchestrator) {
	t.Helper()
	_, orch := withPacks(t)
	if err := orch.AddInstalledPack(orchestrator.InstalledPack{Env: "local",
		Name: name}); err != nil {
		t.Fatal(err)
	}
	outputs := map[string]any{"app_url": "http://localhost:8088"}
	if address != "" {
		outputs[name+"_url"] = address
	}
	if err := store.SetLayerOutputs(orch.DB, "local", orchestrator.AppLayer, outputs,
		"then"); err != nil {
		t.Fatal(err)
	}
	handler, err := (&Server{Forge: orch.Forge, Orch: orch, Audit: orch.Audit,
		Generated: func(name, input string) (string, error) {
			return "made-for-" + name + "-" + input, nil
		}}).Handler()
	if err != nil {
		t.Fatal(err)
	}
	return handler, orch
}

// readSignIn reads the sign-in of the pack name as the admin carol.
func readSignIn(handler http.Handler, name string) *httptest.ResponseRecorder {
	return send(handler, http.MethodPost, "/api/v1/environments/local/packs/"+name+
		"/credentials", "carol", "")
}

// The core signs in to Coder with the admin password before it shows it, as a JSON body
// with the email address of the first user, and shows the user with the value (#387).
func TestAnAdminReadsTheCoderPasswordAfterItSignsIn(t *testing.T) {
	app := &application{status: http.StatusCreated}
	server := httptest.NewServer(app)
	defer server.Close()
	handler, orch := withSignIn(t, "coder", server.URL)
	var body struct {
		Credentials []credential `json:"credentials"`
	}
	decode(t, readSignIn(handler, "coder"), &body)
	want := credential{Key: "admin-password", Title: "Admin password",
		Value: "made-for-coder-admin-password", User: "admin@example.com"}
	if len(body.Credentials) != 1 || body.Credentials[0] != want {
		t.Errorf("credentials = %+v", body.Credentials)
	}
	requests := app.got()
	if len(requests) != 1 || requests[0].method != http.MethodPost ||
		requests[0].path != "/api/v2/users/login" ||
		requests[0].contentType != "application/json" || !maps.Equal(requests[0].fields,
		map[string]string{"email": "admin@example.com",
			"password": "made-for-coder-admin-password"}) {
		t.Errorf("the application got %+v", requests)
	}
	events := eventsOf(t, orch, "pack.credentials_read")
	if len(events) != 1 || events[0].Actor != "carol" {
		t.Fatalf("events = %+v", events)
	}
	if text, _ := json.Marshal(events[0]); strings.Contains(string(text), "made-for") {
		t.Errorf("the audit event holds the value: %s", text)
	}
}

// The sign-in of Keycloak is a password grant of the client admin-cli in the realm master,
// as a form.
func TestTheCoreSignsInToKeycloakWithAForm(t *testing.T) {
	app := &application{status: http.StatusOK}
	server := httptest.NewServer(app)
	defer server.Close()
	handler, _ := withSignIn(t, "keycloak", server.URL+"/")
	var body struct {
		Credentials []credential `json:"credentials"`
	}
	decode(t, readSignIn(handler, "keycloak"), &body)
	if len(body.Credentials) != 1 || body.Credentials[0].User != "admin" {
		t.Errorf("credentials = %+v", body.Credentials)
	}
	requests := app.got()
	if len(requests) != 1 || requests[0].path != "/realms/master/protocol/openid-connect/token" ||
		requests[0].contentType != "application/x-www-form-urlencoded" ||
		!maps.Equal(requests[0].fields, map[string]string{"grant_type": "password",
			"client_id": "admin-cli", "username": "admin",
			"password": "made-for-keycloak-admin-password"}) {
		t.Errorf("the application got %+v", requests)
	}
}

// A password that the application refuses is not in the answer: a person changed it in the
// application, and the dashboard shows only a value that signs in. No audit event says that
// someone read it.
func TestThePasswordThatDoesNotSignInIsNotShown(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized,
		http.StatusForbidden} {
		server := httptest.NewServer(&application{status: status})
		handler, orch := withSignIn(t, "keycloak", server.URL)
		answer := readSignIn(handler, "keycloak")
		if answer.Code != http.StatusConflict ||
			strings.Contains(answer.Body.String(), "made-for") ||
			!strings.Contains(answer.Body.String(), "a person changed the password") {
			t.Errorf("status %d: answer %d %s", status, answer.Code, answer.Body)
		}
		if events := eventsOf(t, orch, "pack.credentials_read"); len(events) != 0 {
			t.Errorf("status %d: events = %+v", status, events)
		}
		server.Close()
	}
}

// When the core cannot tell whether the value signs in, it shows nothing and says why: an
// error of the application, an application that does not answer, or a redirect, which the
// core does not follow with the password.
func TestTheCoreShowsNothingWhenItCannotCheckTheSignIn(t *testing.T) {
	elsewhere := &application{status: http.StatusOK}
	other := httptest.NewServer(elsewhere)
	defer other.Close()
	redirect := httptest.NewServer(http.RedirectHandler(other.URL+"/steal",
		http.StatusTemporaryRedirect))
	defer redirect.Close()
	failing := httptest.NewServer(&application{status: http.StatusInternalServerError})
	defer failing.Close()
	closed := httptest.NewServer(&application{status: http.StatusCreated})
	closed.Close()
	cases := map[string]struct{ address, want string }{
		"an error of the application": {failing.URL, "answers 500"},
		"no answer":                   {closed.URL, "could not check"},
		"a redirect":                  {redirect.URL, "answers 307"},
	}
	for name, c := range cases {
		handler, orch := withSignIn(t, "coder", c.address)
		answer := readSignIn(handler, "coder")
		if answer.Code != http.StatusBadGateway ||
			strings.Contains(answer.Body.String(), "made-for") ||
			!strings.Contains(answer.Body.String(), c.want) {
			t.Errorf("%s: answer %d %s", name, answer.Code, answer.Body)
		}
		if events := eventsOf(t, orch, "pack.credentials_read"); len(events) != 0 {
			t.Errorf("%s: events = %+v", name, events)
		}
	}
	if requests := elsewhere.got(); len(requests) != 0 {
		t.Errorf("the redirect sent the password elsewhere: %+v", requests)
	}
}

// Before the layer of the pack has an address, the core has nothing to sign in to.
func TestAPackWithoutAnAddressShowsNoPassword(t *testing.T) {
	handler, _ := withSignIn(t, "coder", "")
	answer := readSignIn(handler, "coder")
	if answer.Code != http.StatusConflict ||
		!strings.Contains(answer.Body.String(), "Coder has no address yet") {
		t.Errorf("answer %d %s", answer.Code, answer.Body)
	}
}
