package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/awssso/ssotest"
)

// keysCLI records the environment of each call of the aws program.
type keysCLI struct {
	mu    sync.Mutex
	calls [][]string
	envs  [][]string
	// clients stand in for the AWS SDK, whose STS answers who the caller is.
	clients *fakeClients
}

func newKeysCLI() *keysCLI {
	return &keysCLI{clients: &fakeClients{identity: `{"Account":"111122223333","Arn":` +
		`"arn:aws:sts::111122223333:assumed-role/AWSReservedSSO_Operator_0f1c/person@example.com"}`}}
}

func (k *keysCLI) run(_ context.Context, env []string, args ...string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls, k.envs = append(k.calls, args), append(k.envs, env)
	return []byte("{}"), nil
}

// portalServer is a wizard with the stand-in of IAM Identity Center. opened gets the pages
// that the wizard opens in the browser.
func portalServer(t *testing.T) (*Server, http.Handler, *keysCLI, *[]string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AWS_CONFIG_FILE", "")
	cli := newKeysCLI()
	opened := &[]string{}
	var lock sync.Mutex
	server, err := New(context.Background(), Config{DataDir: t.TempDir(), Version: "v9.9.9",
		DashboardURL: "http://127.0.0.1:1", CLI: cli.run, Clients: cli.clients,
		OpenURL: func(address string) {
			lock.Lock()
			defer lock.Unlock()
			*opened = append(*opened, address)
		}})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	return server, handler, cli, opened
}

// approve starts a sign-in, opens its page as the person does and waits for the approval.
func approve(t *testing.T, server *Server, handler http.Handler) map[string]any {
	t.Helper()
	code, started := post(t, server, handler, "/api/aws/portal",
		`{"start_url":"https://example.awsapps.com/start","region":"us-east-1"}`)
	if code != http.StatusOK {
		t.Fatalf("start: status %d, %v", code, started)
	}
	response, err := http.Get(started["verify"].(string))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	return waitForPortal(t, server, handler, portalApproved)
}

// eventually waits until done reports true, for five seconds at most.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}

// currentJob returns the view of the current job.
func (s *Server) currentJob() JobView {
	s.mu.Lock()
	current := s.job
	s.mu.Unlock()
	if current == nil {
		return JobView{}
	}
	return *current.view()
}

func waitForPortal(t *testing.T, server *Server, handler http.Handler, want string) map[string]any {
	t.Helper()
	for range 100 {
		_, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
		if portal, ok := state["portal"].(map[string]any); ok && portal["status"] == want {
			return portal
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the sign-in did not reach %s", want)
	return nil
}

func TestTheWizardSignsInWithIAMIdentityCenterAndKeepsTheKeysInMemory(t *testing.T) {
	ssotest.New(t)
	server, handler, cli, opened := portalServer(t)
	code, started := post(t, server, handler, "/api/aws/portal",
		`{"start_url":"https://example.awsapps.com/start","region":"us-east-1"}`)
	if code != http.StatusOK || started["user_code"] != ssotest.UserCode ||
		!strings.HasSuffix(started["verify"].(string), "/device?user_code="+ssotest.UserCode) {
		t.Fatalf("start: status %d, %v", code, started)
	}
	if len(*opened) != 1 || (*opened)[0] != started["verify"] {
		t.Errorf("the wizard opened %v, want the page of the code", *opened)
	}
	response, err := http.Get(started["verify"].(string))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	waitForPortal(t, server, handler, portalApproved)
	_, accounts := request(t, handler, server.Token(), http.MethodGet, "/api/aws/portal/accounts", "")
	if fmt.Sprint(accounts["accounts"]) != "[map[id:111122223333 name:Fixture]]" {
		t.Errorf("accounts = %v, want the account without its email address", accounts)
	}
	_, roles := request(t, handler, server.Token(), http.MethodGet,
		"/api/aws/portal/roles?account=111122223333", "")
	if fmt.Sprint(roles["roles"]) != "[Operator ReadOnly]" {
		t.Errorf("roles = %v", roles)
	}
	code, body := post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"Operator","region":"us-west-2"}`)
	if code != http.StatusOK {
		t.Fatalf("role: status %d, %v", code, body)
	}
	if server.state.SignIn != SignInPortal || server.state.Profile != "" ||
		server.state.Role != "Operator" || server.state.Account != "111122223333" {
		t.Errorf("state = %+v", server.state)
	}
	if seen := cli.clients.seen(); len(seen) != 1 || seen[0] != ssotest.KeyID {
		t.Errorf("STS saw the keys %v, want those of the role", seen)
	}
	if len(cli.calls) != 0 {
		t.Errorf("the sign-in ran the aws program: %v", cli.calls)
	}
	_, view := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if view["signed_in"] != true {
		t.Errorf("the wizard does not say that it is signed in")
	}
	checkNoSecret(t, view, filepath.Join(server.cfg.DataDir, "setup.json"))
	if entries, _ := os.ReadDir(filepath.Join(os.Getenv("HOME"), ".aws")); len(entries) != 0 {
		t.Errorf("the sign-in wrote %v into ~/.aws without being asked", entries)
	}
	checkRestart(t, server.cfg, cli)
}

// checkRestart starts the wizard again and checks that it holds no sign-in and refuses the
// steps that work in the account, without a call of the aws program.
func checkRestart(t *testing.T, cfg Config, cli *keysCLI) {
	t.Helper()
	restarted, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.signedIn() || restarted.aws().Validate() == nil {
		t.Errorf("a new start of the wizard holds the keys of the old one")
	}
	handler, err := restarted.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	calls := len(cli.calls)
	for _, call := range [][2]string{{http.MethodPost, "/api/aws/remove"},
		{http.MethodGet, "/api/aws/details"}, {http.MethodPost, "/api/review"},
		{http.MethodGet, "/api/aws/bedrock"}} {
		code, body := request(t, handler, restarted.Token(), call[0], call[1], `{"env":"prod"}`)
		if code != http.StatusConflict || !strings.Contains(fmt.Sprint(body["error"]), "sign in to AWS again") {
			t.Errorf("%s %s after a new start: status %d, %v", call[0], call[1], code, body)
		}
	}
	if len(cli.calls) != calls {
		t.Errorf("the aws program ran without a sign-in: %v", cli.calls[calls:])
	}
}

// checkNoSecret fails when the view of the wizard or its saved state shows a secret of the
// sign-in.
func checkNoSecret(t *testing.T, view map[string]any, saved string) {
	t.Helper()
	data, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(view)
	for _, text := range []string{string(encoded), string(data)} {
		for _, secret := range []string{ssotest.AccessToken, ssotest.RefreshToken, ssotest.SecretKey,
			ssotest.SessionToken, ssotest.KeyID, ssotest.ClientSecret, ssotest.DeviceCode,
			"person@example.com", ssotest.AccountEmail} {
			if strings.Contains(text, secret) {
				t.Errorf("the wizard shows %s", secret)
			}
		}
	}
}

func TestTheCacheOfTheAWSCommandLineGetsTheTokenOnlyWhenAsked(t *testing.T) {
	ssotest.New(t)
	server, handler, _, _ := portalServer(t)
	approve(t, server, handler)
	code, body := post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"Operator","region":"us-west-2","cache":true}`)
	if code != http.StatusOK {
		t.Fatalf("status %d, %v", code, body)
	}
	entries, err := os.ReadDir(filepath.Join(os.Getenv("HOME"), ".aws", "sso", "cache"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("the cache holds %v, %v; want one token", entries, err)
	}
}

func TestASignInThatThePersonDeniesFails(t *testing.T) {
	stand := ssotest.New(t)
	stand.Change(func(s *ssotest.Server) { s.Denied = true })
	server, handler, _, _ := portalServer(t)
	post(t, server, handler, "/api/aws/portal",
		`{"start_url":"https://example.awsapps.com/start","region":"us-east-1"}`)
	portal := waitForPortal(t, server, handler, portalFailed)
	if !strings.Contains(portal["error"].(string), "denied") {
		t.Errorf("the failure says %q", portal["error"])
	}
	code, _ := post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"Operator","region":"us-west-2"}`)
	if code != http.StatusBadRequest {
		t.Errorf("a role without an approved sign-in: status %d", code)
	}
}

func TestTheWizardRefusesAStartURLOrAPageThatIsNotHTTPS(t *testing.T) {
	ssotest.New(t)
	server, handler, _, opened := portalServer(t)
	for _, body := range []string{
		`{"start_url":"http://example.awsapps.com/start","region":"us-east-1"}`,
		`{"start_url":"javascript:alert(1)","region":"us-east-1"}`,
		`{"start_url":"https://example.awsapps.com/start x","region":"us-east-1"}`,
		`{"start_url":"https://example.awsapps.com/start","region":"us-east-1; rm"}`,
	} {
		if code, _ := post(t, server, handler, "/api/aws/portal", body); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, code)
		}
	}
	for _, page := range []string{"javascript:alert(1)", "http://example.com/device",
		"file:///etc/passwd", "https:///device"} {
		if err := verifyPage(page); err == nil {
			t.Errorf("the wizard would open %s", page)
		}
	}
	if len(*opened) != 0 {
		t.Errorf("the wizard opened %v", *opened)
	}
}

func TestAJobWaitsForTheSameRoleAndGoesOnAfterTheNewSignIn(t *testing.T) {
	stand := ssotest.New(t)
	server, handler, _, _ := portalServer(t)
	approve(t, server, handler)
	post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"Operator","region":"us-west-2"}`)
	held := server.aws()
	waited := make(chan error, 1)
	err := server.startJob("install", func(ctx context.Context, current *job) error {
		waited <- server.waitForSignIn(current)(ctx)
		_, err := held.retrieve(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the job waits for a sign-in", func() bool {
		return server.currentJob().SignIn == SignInPortal
	})
	stand.Change(func(s *ssotest.Server) { s.Revoked, s.Approved = true, false })
	approve(t, server, handler)
	code, _ := post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"ReadOnly","region":"us-west-2"}`)
	if code != http.StatusBadRequest {
		t.Errorf("another role went on with the job: status %d", code)
	}
	if code, body := post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"Operator","region":"us-west-2"}`); code != http.StatusOK {
		t.Fatalf("the same role: status %d, %v", code, body)
	}
	if err := <-waited; err != nil {
		t.Fatalf("the job did not go on: %v", err)
	}
	eventually(t, "the job ends", func() bool { return server.currentJob().Status != "running" })
	if view := server.currentJob(); view.Status != "done" || view.SignIn != "" {
		t.Errorf("the job ended %s, %q: %s", view.Status, view.SignIn, view.Error)
	}
}

func TestAJobOfAProfileGoesOnWhenTheProfileWorksAgain(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{"sts get-caller-identity": `{"Account":` +
		`"111122223333","Arn":"arn:aws:sts::111122223333:assumed-role/Operator/someone"}`}}
	server, handler := newServer(t, cli)
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	post(t, server, handler, "/api/aws/signin", `{"profile":"team/operator","region":""}`)
	if code, _ := post(t, server, handler, "/api/aws/resume", `{}`); code != http.StatusBadRequest {
		t.Errorf("a resume without a waiting job: status %d", code)
	}
	waited := make(chan error, 1)
	if err := server.startJob("install", func(ctx context.Context, current *job) error {
		err := server.waitForSignIn(current)(ctx)
		waited <- err
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the job waits for a sign-in", func() bool {
		return server.currentJob().SignIn == SignInProfile
	})
	if code, _ := post(t, server, handler, "/api/aws/signin",
		`{"profile":"other","region":""}`); code != http.StatusConflict {
		t.Errorf("another sign-in while a job waits: status %d, want 409", code)
	}
	if code, body := post(t, server, handler, "/api/aws/resume", `{}`); code != http.StatusOK {
		t.Fatalf("resume: status %d, %v", code, body)
	}
	if err := <-waited; err != nil {
		t.Fatalf("the job did not go on: %v", err)
	}
}

func TestTheKeysOfTheEnvironmentAreAWayToSignIn(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "ASIAFIXTUREENV000001")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-environment-secret")
	t.Setenv("AWS_SESSION_TOKEN", "fixture-environment-session")
	t.Setenv("AWS_CREDENTIAL_EXPIRATION", "")
	server, handler, cli, _ := portalServer(t)
	_, profiles := request(t, handler, server.Token(), http.MethodGet, "/api/aws/profiles", "")
	if profiles["environment"] != true {
		t.Errorf("the wizard does not offer the keys of the environment: %v", profiles)
	}
	code, body := post(t, server, handler, "/api/aws/signin", `{"way":"environment","region":""}`)
	if code != http.StatusOK || server.state.SignIn != SignInEnvironment {
		t.Fatalf("status %d, %v, state %+v", code, body, server.state)
	}
	if seen := cli.clients.seen(); len(seen) != 1 || seen[0] != "ASIAFIXTUREENV000001" {
		t.Errorf("STS saw the keys %v, want those of the environment", seen)
	}
	ended := server.waitForSignIn(&job{})(context.Background())
	if !strings.Contains(fmt.Sprint(ended), "Start the wizard again with new keys") {
		t.Errorf("a job with the keys of the environment waits for a sign-in: %v", ended)
	}
}

// chooseNetworkAndModel saves the choices of the steps after the sign-in for the account
// 111122223333 in us-west-2.
func chooseNetworkAndModel(server *Server) {
	server.mu.Lock()
	defer server.mu.Unlock()
	server.state.Account, server.state.Region = "111122223333", "us-west-2"
	server.state.PlaceMode, server.state.Network = "existing", "vpc-0123456789abcdef0"
	server.state.Subnets = []string{"subnet-a", "subnet-b"}
	server.state.KeyChoice = ModelBedrock
	server.state.BedrockModels = map[string]string{"author": "us.example.model"}
}

// choicesKept reports whether the network and the model chosen by chooseNetworkAndModel are
// still saved.
func choicesKept(server *Server) bool {
	server.mu.Lock()
	defer server.mu.Unlock()
	return server.state.Network == "vpc-0123456789abcdef0" && len(server.state.Subnets) == 2 &&
		server.state.KeyChoice == ModelBedrock && len(server.state.BedrockModels) == 1
}

func TestASignInWithIAMIdentityCenterAfterAProfileKeepsTheChoicesOfTheSameAccount(t *testing.T) {
	ssotest.New(t)
	server, handler, _, _ := portalServer(t)
	server.mu.Lock()
	server.state.SignIn, server.state.Profile = SignInProfile, "team/operator"
	server.mu.Unlock()
	chooseNetworkAndModel(server)
	approve(t, server, handler)
	if code, body := post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"Operator","region":"us-west-2"}`); code != http.StatusOK {
		t.Fatalf("role: status %d, %v", code, body)
	}
	if !choicesKept(server) {
		t.Errorf("a sign-in in another way to the same account and region cleared the "+
			"choices: %+v", server.state)
	}
	if code, body := post(t, server, handler, "/api/aws/portal/role",
		`{"account":"111122223333","role":"Operator","region":"us-east-1"}`); code != http.StatusOK {
		t.Fatalf("role in another region: status %d, %v", code, body)
	}
	if server.state.Network != "" || server.state.KeyChoice != "" {
		t.Errorf("a sign-in in another region kept the choices: %+v", server.state)
	}
}

func TestASignInWithAProfileAgainKeepsTheChoicesOfTheSameAccountAndRegion(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{"sts get-caller-identity": `{"Account":` +
		`"111122223333","Arn":"arn:aws:sts::111122223333:assumed-role/Operator/someone"}`}}
	server, handler := newServer(t, cli)
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	if code, body := post(t, server, handler, "/api/aws/signin",
		`{"profile":"team/operator","region":"us-west-2"}`); code != http.StatusOK {
		t.Fatalf("sign-in: status %d, %v", code, body)
	}
	chooseNetworkAndModel(server)
	if code, body := post(t, server, handler, "/api/aws/signin",
		`{"profile":"team/other","region":"us-west-2"}`); code != http.StatusOK {
		t.Fatalf("sign-in again: status %d, %v", code, body)
	}
	if !choicesKept(server) {
		t.Errorf("a new sign-in to the same account and region cleared the choices: %+v",
			server.state)
	}
	if code, body := post(t, server, handler, "/api/aws/signin",
		`{"profile":"team/operator","region":"eu-west-1"}`); code != http.StatusOK {
		t.Fatalf("sign-in in another region: status %d, %v", code, body)
	}
	if server.state.Network != "" || server.state.KeyChoice != "" {
		t.Errorf("a sign-in in another region kept the choices: %+v", server.state)
	}
}
