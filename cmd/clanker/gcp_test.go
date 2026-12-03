package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpauth/gcpauthtest"
	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// gcpOutput is the output of a command, which a test reads while the command runs.
type gcpOutput struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *gcpOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(data)
}

func (o *gcpOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// gcpCommandFor is `clanker gcp` against the stand-in, as the checks run it: with
// CLANKER_TEST_GOOGLE_ENDPOINT and a home of its own. The browser approves at once.
func gcpCommandFor(t *testing.T) (gcpCommand, *gcpOutput, *[]string) {
	t.Helper()
	fake := gcpauthtest.New(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(gcpauth.TestEndpointEnv, fake.URL)
	if err := fake.WriteClient(filepath.Join(home, ".clanker", "gcp")); err != nil {
		t.Fatal(err)
	}
	google, err := gcpauth.Default()
	if err != nil {
		t.Fatal(err)
	}
	out, opened := &gcpOutput{}, &[]string{}
	return gcpCommand{google: google, out: out, open: func(address string) {
		*opened = append(*opened, address)
		if err := gcpauthtest.Browse(address); err != nil {
			t.Error(err)
		}
	}}, out, opened
}

func TestGCPLoginWhoamiAndLogoutShowNoToken(t *testing.T) {
	command, out, opened := gcpCommandFor(t)
	ctx := context.Background()
	for _, args := range [][]string{{"login"}, {"whoami"}, {"logout"}} {
		if err := runGCP(ctx, args, command); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	text := out.String()
	for _, want := range []string{"Signed in to Google Cloud as " + gcpauthtest.Email,
		"The access token is valid until", "Signed out of Google Cloud"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the output has no %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, gcpauthtest.TokenPrefix) {
		t.Fatalf("the output shows a token:\n%s", text)
	}
	if len(*opened) != 1 {
		t.Fatalf("the browser opened %d pages", len(*opened))
	}
	if err := runGCP(ctx, []string{"whoami"}, command); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("whoami after logout gave %v", err)
	}
}

func TestGCPLoginWithoutABrowserPrintsTheAddress(t *testing.T) {
	command, out, opened := gcpCommandFor(t)
	done := make(chan error, 1)
	go func() { done <- runGCP(context.Background(), []string{"login", "--no-browser"}, command) }()
	page := regexp.MustCompile(`http://127\.0\.0\.1:\d+/o/oauth2/auth\?\S+`)
	deadline := time.Now().Add(5 * time.Second)
	for page.FindString(out.String()) == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := gcpauthtest.Browse(page.FindString(out.String())); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(*opened) != 0 {
		t.Fatal("the login opened the browser with --no-browser")
	}
}

func TestGCPRefusesUnknownCommandsAndFlags(t *testing.T) {
	command, _, _ := gcpCommandFor(t)
	for _, args := range [][]string{{}, {"survey-everything"}, {"whoami", "--no-browser"},
		{"logout", "extra"}, {"survey"}, {"survey", "--project", "beta-project", "extra"},
		{"survey", "--project", "beta-project", "--region", "us central"}} {
		if err := runGCP(context.Background(), args, command); err == nil {
			t.Fatalf("%v was accepted", args)
		}
	}
}

// surveyCommand is `clanker gcp` with the fixture project of gcptest behind the stand-in.
func surveyCommand(t *testing.T) (gcpCommand, *gcpOutput, *gcptest.Project) {
	t.Helper()
	command, out, _ := gcpCommandFor(t)
	project := gcptest.Start(t, &gcptest.Project{ID: "beta-project",
		Survey: gcptest.FixtureSurvey()})
	command.google.Endpoints.APIs = project.URL()
	return command, out, project
}

func TestGCPSurveyNeedsASignIn(t *testing.T) {
	command, _, _ := surveyCommand(t)
	err := runGCP(context.Background(), []string{"survey", "--project", "beta-project"}, command)
	if !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("a survey without a sign-in gave %v", err)
	}
}

func TestGCPSurveyPrintsTheReport(t *testing.T) {
	command, out, project := surveyCommand(t)
	ctx := context.Background()
	if err := runGCP(ctx, []string{"login"}, command); err != nil {
		t.Fatal(err)
	}
	if err := runGCP(ctx, []string{"survey", "--project", "beta-project", "--check-model"},
		command); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Survey of the project beta-project in us-central1",
		"run.googleapis.com", "Cloud Run: run.jobs.create (missing)",
		"Model claude-opus-5-5 on Vertex AI answers: yes"} {
		if !strings.Contains(text, want) {
			t.Errorf("the output has no %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, gcpauthtest.TokenPrefix) {
		t.Fatalf("the output shows a token:\n%s", text)
	}
	for _, call := range project.Calls("") {
		if !strings.HasPrefix(call.Token, gcpauthtest.TokenPrefix+"access-") {
			t.Fatalf("%s carried the token %q", call.Method, call.Token)
		}
	}
}

func TestGCPSurveyPrintsJSON(t *testing.T) {
	command, out, _ := surveyCommand(t)
	ctx := context.Background()
	if err := runGCP(ctx, []string{"login"}, command); err != nil {
		t.Fatal(err)
	}
	signedIn := len(out.String())
	if err := runGCP(ctx, []string{"survey", "--project", "beta-project", "--region",
		"us-central1", "--json"}, command); err != nil {
		t.Fatal(err)
	}
	var report gcpsurvey.Report
	if err := json.Unmarshal([]byte(out.String()[signedIn:]), &report); err != nil {
		t.Fatal(err)
	}
	if report.Project != "beta-project" || report.DenyGuard.OnOrganization != gcpsurvey.No ||
		report.Model.Answers != "" {
		t.Fatalf("report %+v", report)
	}
}
