package setup

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpauth/gcpauthtest"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// gcpServer is a wizard whose Google Cloud sign-in goes to the stand-in, with the target
// Google Cloud chosen. opened returns the pages that the wizard opened in the browser.
func gcpServer(t *testing.T) (*Server, http.Handler, *gcpauthtest.Server, func() []string) {
	t.Helper()
	fake := gcpauthtest.New(t)
	dir := filepath.Join(t.TempDir(), "gcp")
	if err := fake.WriteClient(dir); err != nil {
		t.Fatal(err)
	}
	google := &gcpauth.Google{Dir: dir, Endpoints: gcpauth.StandIn(fake.URL),
		Secrets: gcpauth.FileSecrets{Path: filepath.Join(dir, "token.json")},
		HTTP:    gcpauth.NewHTTPClient(nil), Wait: 5 * time.Second}
	var lock sync.Mutex
	pages := []string{}
	server, err := New(context.Background(), Config{DataDir: t.TempDir(), Version: "v9.9.9",
		DashboardURL: "http://127.0.0.1:1", Google: google, OpenURL: func(address string) {
			lock.Lock()
			defer lock.Unlock()
			pages = append(pages, address)
		}})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	if code, body := post(t, server, handler, "/api/target",
		`{"target":"gcp","env":"prod"}`); code != http.StatusOK {
		t.Fatalf("target: status %d, %v", code, body)
	}
	return server, handler, fake, func() []string {
		lock.Lock()
		defer lock.Unlock()
		return append([]string{}, pages...)
	}
}

func get(t *testing.T, server *Server, handler http.Handler, path string) (int, map[string]any) {
	t.Helper()
	return request(t, handler, server.Token(), http.MethodGet, path, "")
}

// gcpState returns the view of the Google Cloud sign-in in the state of the wizard.
func gcpState(t *testing.T, server *Server, handler http.Handler) map[string]any {
	t.Helper()
	code, state := get(t, server, handler, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("state: status %d, %v", code, state)
	}
	return state["gcp"].(map[string]any)
}

// signInWithGoogle starts the sign-in in the wizard, opens its page as the browser does and
// waits until the wizard sees the end of the sign-in.
func signInWithGoogle(t *testing.T, server *Server, handler http.Handler) {
	t.Helper()
	code, started := post(t, server, handler, "/api/gcp/signin", "")
	if code != http.StatusOK || started["status"] != gcpWaiting {
		t.Fatalf("sign-in: status %d, %v", code, started)
	}
	if err := gcpauthtest.Browse(started["url"].(string)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the sign-in with Google", func() bool {
		return gcpState(t, server, handler)["status"] == gcpApproved
	})
}

func TestTheWizardSignsInWithGoogle(t *testing.T) {
	server, handler, _, opened := gcpServer(t)
	code, checks := get(t, server, handler, "/api/checks?target=gcp")
	if code != http.StatusOK || checks["ready"] != true {
		t.Fatalf("checks: status %d, %v", code, checks)
	}
	signInWithGoogle(t, server, handler)
	if pages := opened(); len(pages) != 1 || !strings.Contains(pages[0], "/o/oauth2/auth?") {
		t.Fatalf("the wizard opened %v", pages)
	}
	view := gcpState(t, server, handler)
	if view["email"] != gcpauthtest.Email || view["url"] != nil {
		t.Fatalf("view %v", view)
	}
}

func TestTheWizardKeepsTheProjectAndNoPrivateValue(t *testing.T) {
	server, handler, _, _ := gcpServer(t)
	signInWithGoogle(t, server, handler)
	code, listed := get(t, server, handler, "/api/gcp/projects")
	if code != http.StatusOK || len(listed["projects"].([]any)) != 3 {
		t.Fatalf("projects: status %d, %v", code, listed)
	}
	code, state := post(t, server, handler, "/api/gcp/project", `{"project":"beta-project"}`)
	if code != http.StatusOK || state["gcp_project"] != "beta-project" {
		t.Fatalf("project: status %d, %v", code, state)
	}
	saved, err := os.ReadFile(filepath.Join(server.cfg.DataDir, "setup.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{gcpauthtest.TokenPrefix, gcpauthtest.Email} {
		if strings.Contains(string(saved), private) {
			t.Fatalf("setup.json holds %q:\n%s", private, saved)
		}
	}
}

func TestTheWizardDoesNotCreateInGoogleCloud(t *testing.T) {
	server, handler, _, _ := gcpServer(t)
	for _, path := range []string{"/api/review", "/api/deploy"} {
		code, refused := post(t, server, handler, path, "")
		if code != http.StatusBadRequest || !strings.Contains(refused["error"].(string),
			"Google Cloud") {
			t.Fatalf("%s: status %d, %v", path, code, refused)
		}
	}
}

func TestTheWizardChoosesOnlyAProjectThatThePersonCanSee(t *testing.T) {
	server, handler, _, _ := gcpServer(t)
	signInWithGoogle(t, server, handler)
	for _, body := range []string{`{"project":"hidden-project"}`, `{"project":"Bad Name"}`,
		`{"project":""}`} {
		if code, answer := post(t, server, handler, "/api/gcp/project", body); code !=
			http.StatusBadRequest {
			t.Fatalf("%s: status %d, %v", body, code, answer)
		}
	}
	if server.state.GCPProject != "" {
		t.Fatalf("project %q", server.state.GCPProject)
	}
}

func TestTheWizardAsksForANewSignInWhenGoogleEndedIt(t *testing.T) {
	server, handler, fake, _ := gcpServer(t)
	if code, _ := get(t, server, handler, "/api/gcp/projects"); code != http.StatusConflict {
		t.Fatalf("projects without a sign-in: status %d, want 409", code)
	}
	signInWithGoogle(t, server, handler)
	fake.RevokeAll()
	code, answer := get(t, server, handler, "/api/gcp/projects")
	if code != http.StatusConflict || !strings.Contains(answer["error"].(string), "sign in") {
		t.Fatalf("projects: status %d, %v", code, answer)
	}
}

func TestTheWizardShowsWhyASignInWithGoogleFailed(t *testing.T) {
	server, handler, _, _ := gcpServer(t)
	code, started := post(t, server, handler, "/api/gcp/signin", "")
	if code != http.StatusOK {
		t.Fatalf("sign-in: status %d, %v", code, started)
	}
	page, err := url.Parse(started["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Get(page.Query().Get("redirect_uri") + "/?state=forged&code=forged")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	eventually(t, "the failed sign-in", func() bool {
		return gcpState(t, server, handler)["status"] == gcpFailed
	})
	if view := gcpState(t, server, handler); !strings.Contains(view["error"].(string),
		"state") || view["email"] != nil {
		t.Fatalf("view %v", view)
	}
}

func TestGoogleCloudNeedsTheClientOfSRC(t *testing.T) {
	server, handler, _, _ := gcpServer(t)
	if err := os.Remove(server.google.ClientPath()); err != nil {
		t.Fatal(err)
	}
	code, checks := get(t, server, handler, "/api/checks?target=gcp")
	if code != http.StatusOK || checks["ready"] != false {
		t.Fatalf("checks: status %d, %v", code, checks)
	}
	fix := checks["checks"].([]any)[0].(map[string]any)["fix"].(string)
	if !strings.Contains(fix, server.google.ClientPath()) {
		t.Fatalf("the fix does not name the file: %q", fix)
	}
	code, answer := post(t, server, handler, "/api/gcp/signin", "")
	if code != http.StatusBadRequest || !strings.Contains(answer["error"].(string),
		gcpauth.ClientFile) {
		t.Fatalf("sign-in: status %d, %v", code, answer)
	}
}

func TestGoogleCloudLeavesAnInstallationOnAWSAlone(t *testing.T) {
	server, handler, _, _ := gcpServer(t)
	server.mu.Lock()
	server.state.Target, server.state.Env, server.state.Installed = TargetAWS, "prod", true
	server.mu.Unlock()
	code, answer := post(t, server, handler, "/api/target", `{"target":"gcp","env":"other"}`)
	if code != http.StatusBadRequest || !strings.Contains(answer["error"].(string), "--data") {
		t.Fatalf("target: status %d, %v", code, answer)
	}
	if server.state.Target != TargetAWS || server.state.Env != "prod" {
		t.Fatalf("state %s %s", server.state.Target, server.state.Env)
	}
	if code, answer := post(t, server, handler, "/api/target",
		`{"target":"aws","env":"prod"}`); code != http.StatusOK {
		t.Fatalf("aws again: status %d, %v", code, answer)
	}
}

// gcpSurveyed is a wizard signed in to Google with the project beta-project chosen, whose
// survey reaches the fixture project of gcptest.
func gcpSurveyed(t *testing.T) (*Server, http.Handler, *gcpauthtest.Server, *gcptest.Project) {
	t.Helper()
	server, handler, fake, _ := gcpServer(t)
	signInWithGoogle(t, server, handler)
	if code, answer := post(t, server, handler, "/api/gcp/project",
		`{"project":"beta-project"}`); code != http.StatusOK {
		t.Fatalf("project: status %d, %v", code, answer)
	}
	project := gcptest.Start(t, &gcptest.Project{ID: "beta-project",
		Survey: gcptest.FixtureSurvey()})
	server.google.Endpoints.APIs = project.URL()
	return server, handler, fake, project
}

func TestTheWizardSurveysTheChosenProject(t *testing.T) {
	server, handler, _, project := gcpSurveyed(t)
	code, report := post(t, server, handler, "/api/gcp/survey",
		`{"region":"us-central1","check_model":true}`)
	if code != http.StatusOK {
		t.Fatalf("survey: status %d, %v", code, report)
	}
	apis := report["apis"].(map[string]any)
	model := report["model"].(map[string]any)
	if fmt.Sprint(apis["missing"]) != "[run.googleapis.com]" || model["answers"] != "yes" {
		t.Fatalf("report %v", report)
	}
	if server.state.GCPRegion != "us-central1" {
		t.Fatalf("region %q", server.state.GCPRegion)
	}
	if calls := project.Calls("aiplatform.endpoints.rawPredict"); len(calls) != 1 {
		t.Fatalf("%d calls of the model", len(calls))
	}
	for _, call := range project.Calls("") {
		if !strings.HasPrefix(call.Token, gcpauthtest.TokenPrefix+"access-") {
			t.Fatalf("%s carried the token %q, not the one of the sign-in", call.Method,
				call.Token)
		}
	}
}

func TestTheWizardSurveysOnlyAChosenProjectInARegion(t *testing.T) {
	server, handler, _, _ := gcpServer(t)
	if code, _ := post(t, server, handler, "/api/gcp/survey",
		`{"region":"us-central1"}`); code != http.StatusBadRequest {
		t.Fatalf("a survey without a project: status %d", code)
	}
	server, handler, fake, _ := gcpSurveyed(t)
	if code, _ := post(t, server, handler, "/api/gcp/survey",
		`{"region":"us central"}`); code != http.StatusBadRequest {
		t.Fatalf("a survey in a region that is not valid: status %d", code)
	}
	fake.RevokeAll()
	if code, _ := post(t, server, handler, "/api/gcp/survey",
		`{"region":"us-central1"}`); code != http.StatusConflict {
		t.Fatalf("a survey after the sign-in ended: status %d, want 409", code)
	}
}
