package setup

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/awssso"
	"github.com/statik/site-reliability-clanker/internal/awssso/ssotest"
)

// loginConfig has a profile of an sso-session, a profile with its own portal, and a profile
// of another tool.
const loginConfig = `[profile team]
sso_session = team
sso_account_id = 111122223333
sso_role_name = Operator
region = us-west-2

[sso-session team]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile legacy]
sso_start_url = https://legacy.awsapps.com/start
sso_region = us-east-1

[profile tool]
credential_process = HOME/process
`

// loginServer is a wizard whose browser approves each sign-in that it opens on the
// stand-in of IAM Identity Center.
func loginServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	ssotest.New(t)
	server, err := New(context.Background(), Config{DataDir: t.TempDir(), Version: "v9.9.9",
		DashboardURL: "http://127.0.0.1:1", Clients: &fakeClients{}, AWSRoot: t.TempDir(),
		OpenURL: func(address string) {
			if response, err := http.Get(address); err == nil {
				response.Body.Close()
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	return server, handler
}

func TestTheSignInOfAProfileSavesTheTokenOfItsPortal(t *testing.T) {
	for name, portal := range map[string]awssso.Portal{
		"team":   {StartURL: "https://example.awsapps.com/start", Session: "team"},
		"legacy": {StartURL: "https://legacy.awsapps.com/start"},
	} {
		t.Run(name, func(t *testing.T) {
			home := fixtureHome(t, loginConfig)
			server, _ := loginServer(t)
			lines := []string{}
			err := server.loginProfile(context.Background(), name, func(line string) {
				lines = append(lines, line)
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(awssso.CachePath(home, portal)); err != nil {
				t.Fatalf("the token is not in the cache of the profile: %v", err)
			}
			if len(lines) != 1 || !strings.Contains(lines[0], "with the code "+ssotest.UserCode) {
				t.Errorf("the log of the sign-in is %q, want the code", lines)
			}
		})
	}
}

// After the sign-in, the AWS SDK signs the calls of the profile with the role credentials
// of its portal, which it gets with the saved token.
func TestAProfileWorksAfterItsSignIn(t *testing.T) {
	fixtureHome(t, loginConfig)
	server, _ := loginServer(t)
	stand := newSTSStandIn(t)
	if _, err := realSession("team", nil).WhoAmI(context.Background()); err == nil {
		t.Fatal("the profile worked before its sign-in")
	}
	if err := server.loginProfile(context.Background(), "team", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := realSession("team", nil).WhoAmI(context.Background()); err != nil {
		t.Fatalf("the profile after its sign-in: %v", err)
	}
	if seen := stand.seen(); len(seen) == 0 || seen[len(seen)-1] != ssotest.KeyID {
		t.Errorf("STS saw %v, want the role credentials of the portal", seen)
	}
}

func TestTheSignInOfAProfileOfAnotherToolSaysWhatToDo(t *testing.T) {
	home := fixtureHome(t, loginConfig)
	server, handler := loginServer(t)
	for _, profile := range []string{"tool", "missing"} {
		err := server.loginProfile(context.Background(), profile, func(string) {})
		if err == nil || !strings.Contains(err.Error(), "sign in with that tool") {
			t.Errorf("%s: error = %v", profile, err)
		}
	}
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	code, body := post(t, server, handler, "/api/aws/login", `{"profile":"tool","region":""}`)
	if code != http.StatusOK || body["started"] != true {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	if job := waitJob(t, server); job.Status != "failed" ||
		!strings.Contains(job.Error, "does not sign in with IAM Identity Center") {
		t.Errorf("job = %+v", job)
	}
	if entries, _ := os.ReadDir(filepath.Join(home, ".aws", "sso", "cache")); len(entries) != 0 {
		t.Errorf("the sign-in of another tool wrote %d tokens", len(entries))
	}
}

// While a step waits for a new sign-in of its profile, Sign in signs the profile in without a
// job of its own: the code goes into the log of the step, which waits for Continue.
func TestASignInOfTheProfileWhileAStepWaitsWritesIntoItsLog(t *testing.T) {
	home := fixtureHome(t, loginConfig)
	server, handler := loginServer(t)
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	server.mu.Lock()
	server.state.SignIn, server.state.Profile = SignInProfile, "team"
	server.mu.Unlock()
	waited := make(chan error, 1)
	if err := server.startJob("install", func(ctx context.Context, current *job) error {
		err := server.waitForSignIn(current)(ctx)
		waited <- err
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the step waits for a sign-in", func() bool {
		return server.currentJob().SignIn == SignInProfile
	})
	if code, _ := post(t, server, handler, "/api/aws/login",
		`{"profile":"legacy","region":""}`); code != http.StatusBadRequest {
		t.Errorf("a sign-in of another profile while the step waits: status %d", code)
	}
	code, body := post(t, server, handler, "/api/aws/login", `{"profile":"team","region":""}`)
	if code != http.StatusOK || body["started"] != true {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	eventually(t, "the profile is signed in", func() bool {
		lines := strings.Join(server.currentJob().Lines, "\n")
		return strings.Contains(lines, "The profile team is signed in")
	})
	lines := strings.Join(server.currentJob().Lines, "\n")
	if !strings.Contains(lines, "with the code "+ssotest.UserCode) {
		t.Errorf("the log of the step lacks the code:\n%s", lines)
	}
	portal := awssso.Portal{StartURL: "https://example.awsapps.com/start", Session: "team"}
	if _, err := os.Stat(awssso.CachePath(home, portal)); err != nil {
		t.Errorf("the token is not in the cache of the profile: %v", err)
	}
	if view := server.currentJob(); view.Name != "install" || view.Status != "running" {
		t.Errorf("the sign-in replaced the waiting step: %+v", view)
	}
	server.mu.Lock()
	close(server.resume)
	server.resume = nil
	server.mu.Unlock()
	if err := <-waited; err != nil {
		t.Fatalf("the step did not go on: %v", err)
	}
}
