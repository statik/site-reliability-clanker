package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeCaller answers who signed in for fakeClients from a table keyed by the service and
// the operation, "sts get-caller-identity", and records each call.
type fakeCaller struct {
	calls   [][]string
	answers map[string]string
	errors  map[string]error
}

func newServer(t *testing.T, caller *fakeCaller) (*Server, http.Handler) {
	t.Helper()
	server, err := New(context.Background(), Config{DataDir: t.TempDir(), Version: "v9.9.9",
		DashboardURL: "http://127.0.0.1:1", Clients: &fakeClients{caller: caller},
		AWSRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	return server, handler
}

func request(t *testing.T, handler http.Handler, token, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1:7069"+path, strings.NewReader(body))
	req.Header.Set("X-Setup-Token", token)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	var decoded map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	return recorder.Code, decoded
}

func TestAPIRefusesARequestWithoutTheToken(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	for _, token := range []string{"", "wrong", server.Token() + "x"} {
		status, body := request(t, handler, token, http.MethodGet, "/api/state", "")
		if status != http.StatusUnauthorized {
			t.Fatalf("token %q: status %d, want 401", token, status)
		}
		if !strings.Contains(body["error"].(string), "clanker setup") {
			t.Fatalf("token %q: the error does not say what to do: %v", token, body["error"])
		}
	}
	if status, _ := request(t, handler, server.Token(), http.MethodGet, "/api/state", ""); status != 200 {
		t.Fatalf("right token: status %d, want 200", status)
	}
}

func TestHandlerRefusesAnotherHostName(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	for host, want := range map[string]int{"127.0.0.1:7069": 200, "localhost:7069": 200,
		"evil.example:7069": 403, "127.0.0.1:9999": 403} {
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/api/state", nil)
		req.Host = host
		req.Header.Set("X-Setup-Token", server.Token())
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != want {
			t.Errorf("host %s: status %d, want %d", host, recorder.Code, want)
		}
	}
}

func TestPagesAreServedWithoutTheToken(t *testing.T) {
	_, handler := newServer(t, &fakeCaller{})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7069/", nil))
	if recorder.Code != 200 || !strings.Contains(recorder.Body.String(), "app.js") {
		t.Fatalf("the wizard page was not served: %d", recorder.Code)
	}
}

func TestTargetIsValidated(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	cases := map[string]int{
		`{"target":"gcp","env":"prod-1"}`:                         200,
		`{"target":"azure","env":"prod-1"}`:                       400,
		`{"target":"gcp","env":"bad name"}`:                       400,
		`{"target":"aws","env":"X"}`:                              400,
		`{"target":"aws","env":"bad name"}`:                       400,
		`{"target":"aws","env":"prod-1"}`:                         200,
		`{"target":"local","env":"ignored","operator":"Sam Lee"}`: 200,
		`{"target":"local"}`:                                      400,
		`{"target":"local","operator":"42"}`:                      400,
		`not json`:                                                400,
		`{"target":"aws","env":"prod-1","t3_approvers":2}`:        200,
		`{"target":"aws","env":"prod-1","t3_approvers":3}`:        400,
		`{"target":"aws","env":"prod-1","t3_approvers":-1}`:       400,
		`{"target":"aws","env":"prod-1","t3_approvers":"2"}`:      400,
	}
	for body, want := range cases {
		if status, _ := request(t, handler, server.Token(), http.MethodPost, "/api/target", body); status != want {
			t.Errorf("%s: status %d, want %d", body, status, want)
		}
	}
	if server.state.Env != "local" && server.state.Env != "prod-1" {
		t.Fatalf("env = %q", server.state.Env)
	}
}

func TestTheNumberOfT3ApproversIsOneUnlessThePersonChoosesTwo(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	// In this order the last choice is 1, which the deployed environment must keep.
	for _, step := range []struct {
		body string
		want int
	}{
		{`{"target":"aws","env":"prod-1"}`, 1},
		{`{"target":"aws","env":"prod-1","t3_approvers":2}`, 2},
		{`{"target":"local","operator":"Sam Lee","t3_approvers":1}`, 1},
	} {
		if status, _ := post(t, server, handler, "/api/target", step.body); status != 200 {
			t.Fatalf("%s: status %d", step.body, status)
		}
		_, view := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
		if got := view["state"].(map[string]any)["t3_approvers"]; got != float64(step.want) {
			t.Errorf("%s: t3_approvers = %v, want %d", step.body, got, step.want)
		}
	}
	// The runbooks repository of an environment that exists holds the number already.
	server.state.Deployed = true
	post(t, server, handler, "/api/target", `{"target":"local","operator":"Sam Lee",
		"t3_approvers":2}`)
	if server.state.T3Approvers != 1 {
		t.Errorf("a deployed environment changed to %d approvers", server.state.T3Approvers)
	}
}

func TestAnInstalledAWSEnvironmentKeepsItsNumberAndTheLocalTargetChoosesAgain(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod-1","t3_approvers":2}`)
	server.state.Installed = true
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod-1","t3_approvers":1}`)
	if server.state.T3Approvers != 2 {
		t.Errorf("the installed environment changed to %d approvers", server.state.T3Approvers)
	}
	post(t, server, handler, "/api/target", `{"target":"local","operator":"Sam Lee",
		"t3_approvers":1}`)
	if server.state.T3Approvers != 1 || server.state.Operator != "Sam Lee" {
		t.Errorf("the local target got %d approvers and the operator %q", server.state.T3Approvers,
			server.state.Operator)
	}
}

func TestTheWizardStartsTheLocalControlPlaneWithTheChosenNumberAndPacks(t *testing.T) {
	var started atomic.Int64
	var packs atomic.Value
	dashboard := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if started.Load() == 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(dashboard.Close)
	oldLook, oldDocker := LookPath, DockerAnswers
	t.Cleanup(func() { LookPath, DockerAnswers = oldLook, oldDocker })
	LookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	DockerAnswers = func() bool { return true }
	t.Setenv("OPENROUTER_API_KEY", "")
	server, err := New(context.Background(), Config{DataDir: t.TempDir(),
		DashboardURL: dashboard.URL,
		Packs: []PackChoice{{Name: "paperboat", Title: "Paperboat"},
			{Name: "nginx", Title: "Nginx"}, {Name: "coder", Title: "Coder"}},
		StartLocal: func(_ context.Context, env, operator string, t3Approvers int,
			chosen []string) error {
			if env != "local" || operator != "Sam Lee" {
				return errors.New("the start got another environment or operator")
			}
			packs.Store(strings.Join(chosen, " "))
			started.Store(int64(t3Approvers))
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	token := server.Token()
	if status, body := request(t, handler, token, http.MethodPost, "/api/target",
		`{"target":"local","operator":"Sam Lee","packs":["nginx","nginx"]}`); status != 400 ||
		!strings.Contains(fmt.Sprint(body), "chosen twice") {
		t.Errorf("a pack chosen twice: %d %s", status, body)
	}
	if review := strings.Join(changeLines(server.localCreates()), "\n"); !strings.Contains(review,
		"The applications Paperboat") {
		t.Errorf("with no choice the review names the first pack:\n%s", review)
	}
	post(t, server, handler, "/api/target", `{"target":"local","operator":"Sam Lee",
		"t3_approvers":2,"packs":["paperboat","nginx"]}`)
	post(t, server, handler, "/api/model", `{"choice":"live","key":"sk-or-v1-0123456789abcdef"}`)
	deploy(t, server, handler)
	if got := started.Load(); got != 2 {
		t.Errorf("the control plane started with %d approvers of tier T3, want 2", got)
	}
	if got := packs.Load(); got != "paperboat nginx" {
		t.Errorf("the control plane started with the packs %v", got)
	}
}

func TestStateIsSavedWithoutTheKey(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	token := server.Token()
	const key = "sk-or-v1-0123456789abcdef0123456789"
	request(t, handler, token, http.MethodPost, "/api/target", `{"target":"aws","env":"prod-1"}`)
	if status, _ := request(t, handler, token, http.MethodPost, "/api/model",
		`{"choice":"live","key":"`+key+`"}`); status != 200 {
		t.Fatalf("key: status %d", status)
	}
	saved, err := os.ReadFile(filepath.Join(server.cfg.DataDir, "setup.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), key) {
		t.Fatal("the saved state contains the model key")
	}
	if !strings.Contains(string(saved), `"key_choice": "live"`) {
		t.Fatalf("the saved state does not record the choice: %s", saved)
	}
	_, state := request(t, handler, token, http.MethodGet, "/api/state", "")
	if raw, _ := json.Marshal(state); strings.Contains(string(raw), key) {
		t.Fatal("the state answer contains the model key")
	}
}

func TestKeyThatIsNotAKeyIsRefused(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	for _, key := range []string{"", "short", `"sk-or-v1-0123456789abcdef0123456789"`, "two words that are long enough"} {
		body, _ := json.Marshal(map[string]string{"choice": "live", "key": key})
		if status, _ := request(t, handler, server.Token(), http.MethodPost, "/api/model", string(body)); status != 400 {
			t.Errorf("key %q: status %d, want 400", key, status)
		}
	}
}

func TestSignInAsksForLoginWhenTheSessionExpired(t *testing.T) {
	caller := &fakeCaller{errors: map[string]error{
		"sts get-caller-identity": errors.New("operation error STS: GetCallerIdentity, failed " +
			"to sign request: failed to retrieve credentials: failed to refresh cached " +
			"credentials, refresh cached SSO token failed")}}
	server, handler := newServer(t, caller)
	request(t, handler, server.Token(), http.MethodPost, "/api/target", `{"target":"aws","env":"prod-1"}`)
	status, _ := request(t, handler, server.Token(), http.MethodPost, "/api/aws/signin",
		`{"profile":"sandbox","region":"us-east-1"}`)
	if status != http.StatusConflict {
		t.Fatalf("status %d, want 409", status)
	}
	if server.state.Account != "" {
		t.Fatal("the account was saved although the sign-in failed")
	}
}

func TestSignInRefusesNamesThatAreNotNames(t *testing.T) {
	caller := &fakeCaller{}
	server, handler := newServer(t, caller)
	request(t, handler, server.Token(), http.MethodPost, "/api/target", `{"target":"aws","env":"prod-1"}`)
	for _, body := range []string{`{"profile":"a b","region":"us-east-1"}`,
		`{"profile":"ok","region":"us-east-1; rm"}`, `{"profile":"--debug x","region":"us-east-1"}`} {
		if status, _ := request(t, handler, server.Token(), http.MethodPost, "/api/aws/signin", body); status != 400 {
			t.Errorf("%s: status %d, want 400", body, status)
		}
	}
	if len(caller.calls) != 0 {
		t.Fatalf("AWS was called for a name that is not valid: %v", caller.calls)
	}
}

func TestDeployNeedsAReview(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	request(t, handler, server.Token(), http.MethodPost, "/api/target",
		`{"target":"local","operator":"Sam Lee"}`)
	status, body := request(t, handler, server.Token(), http.MethodPost, "/api/deploy", "")
	if status != 400 || !strings.Contains(body["error"].(string), "review") {
		t.Fatalf("status %d, error %v", status, body["error"])
	}
}

func TestChecksReportWhatIsMissingAndHowToFixIt(t *testing.T) {
	oldLook, oldDocker := LookPath, DockerAnswers
	defer func() { LookPath, DockerAnswers = oldLook, oldDocker }()
	LookPath = func(name string) (string, error) {
		if name == "kind" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	DockerAnswers = func() bool { return false }
	checks, err := Checks(TargetLocal)
	if err != nil {
		t.Fatal(err)
	}
	missing := Missing(checks)
	if len(missing) != 2 || missing[0] != "kind" || missing[1] != "Docker daemon" {
		t.Fatalf("missing = %v", missing)
	}
	for _, check := range checks {
		if !check.OK && check.Fix == "" {
			t.Errorf("%s is missing and has no fix", check.Name)
		}
	}
	awsChecks, _ := Checks(TargetAWS)
	if len(Missing(awsChecks)) != 0 {
		t.Fatalf("the AWS target must not need kind or Docker: %v", Missing(awsChecks))
	}
	if _, err := Checks("mars"); err == nil {
		t.Fatal("no error for a target that does not exist")
	}
}

func TestStateSaysWhenTheAppShowsTheWizard(t *testing.T) {
	for _, inApp := range []bool{false, true} {
		server, err := New(context.Background(), Config{DataDir: t.TempDir(),
			DashboardURL: "http://127.0.0.1:1", InApp: inApp})
		if err != nil {
			t.Fatal(err)
		}
		handler, err := server.Handler("127.0.0.1:7069")
		if err != nil {
			t.Fatal(err)
		}
		_, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
		if state["in_app"] != inApp {
			t.Errorf("in_app is %v, want %v", state["in_app"], inApp)
		}
	}
}

func TestTheRecordedAnswersAreNotAChoice(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	token := server.Token()
	request(t, handler, token, http.MethodPost, "/api/target",
		`{"target":"local","operator":"Sam Lee"}`)
	status, body := request(t, handler, token, http.MethodPost, "/api/model",
		`{"choice":"recorded"}`)
	if status != 400 || !strings.Contains(body["error"].(string), "does not exist") {
		t.Fatalf("status %d, error %v", status, body["error"])
	}
	request(t, handler, token, http.MethodPost, "/api/review", "")
	status, body = request(t, handler, token, http.MethodPost, "/api/deploy", "")
	if status != 400 || !strings.Contains(body["error"].(string), "choose a language model") {
		t.Fatalf("deploy with no choice: status %d, error %v", status, body["error"])
	}
}

func TestASavedChoiceOfTheRecordedAnswersMakesThePersonChooseAgain(t *testing.T) {
	dir := t.TempDir()
	saved := `{"target":"local","env":"local","key_choice":"recorded","deployed":true}`
	if err := os.WriteFile(filepath.Join(dir, "setup.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	server, err := New(context.Background(), Config{DataDir: dir,
		DashboardURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	_, view := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if choice := view["state"].(map[string]any)["key_choice"]; choice != "" {
		t.Fatalf("the choice is %q, want none", choice)
	}
	status, body := request(t, handler, server.Token(), http.MethodPost, "/api/deploy", "")
	if status != 400 || !strings.Contains(body["error"].(string), "choose a language model") {
		t.Fatalf("status %d, error %v", status, body["error"])
	}
}

// changeLines returns the text of each change of a review.
func changeLines(changes []Change) []string {
	lines := []string{}
	for _, c := range changes {
		lines = append(lines, fmt.Sprintf("%v", c))
	}
	return lines
}
