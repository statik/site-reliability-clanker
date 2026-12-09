package api

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

const pushVars = "platform/stacks/local/50-app/terraform.tfvars"

// outputRunner plans each layer with one output that changes: a change of tier T2.
type outputRunner struct{}

func (outputRunner) Run(_ context.Context, job jobspec.Job) (jobspec.Result, error) {
	if job.Spec.Kind == jobspec.KindApply {
		return jobspec.Result{Status: jobspec.StatusOK,
			Outputs: map[string]any{"replicas": 2}}, nil
	}
	plan := []byte("a plan of " + job.Spec.Layer)
	return jobspec.Result{Status: jobspec.StatusOK, Plan: plan, PlanSHA256: jobspec.SHA256(plan),
		PlanJSON: []byte(`{"output_changes":{"replicas":{"actions":["update"],` +
			`"before":1,"after":2}}}`)}, nil
}

// pushSite is a control plane with the sign-in, served over HTTP. A person signs in to git
// with the password secret-<name>; another password is a token that does not work.
type pushSite struct {
	url    string
	server *Server
	orch   *orchestrator.Orchestrator
}

// identifyByPassword names the user of a request by the basic authentication of git.
func identifyByPassword(orch *orchestrator.Orchestrator) func(*http.Request) (
	orchestrator.User, error) {
	return func(r *http.Request) (orchestrator.User, error) {
		name, password, ok := r.BasicAuth()
		if !ok || password != "secret-"+name {
			return orchestrator.User{}, ErrNotSignedIn
		}
		return orch.GetUser(name)
	}
}

// seedPushForge returns a forge with the runbooks and a platform with one value of a pack,
// on a database with the people carol (admin), alice (approver) and dave (viewer), where
// layer 40-platform is applied.
func seedPushForge(t *testing.T) (*sql.DB, *forge.Forge) {
	t.Helper()
	db := storetest.Open(t)
	f := forge.New(db)
	if err := f.Seed(orchestrator.RunbooksRepo, packtest.Runbooks(t), "Seed runbooks"); err != nil {
		t.Fatal(err)
	}
	code := fstest.MapFS{"stacks/local/50-app/terraform.tfvars": {Data: []byte(
		"api_replicas = 1\n")}}
	if err := f.Seed(orchestrator.PlatformRepo, map[string]fs.FS{"platform": code},
		"Seed platform"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('carol', 'Carol Reyes', 'admin', 'carol@example.com'),
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('dave', 'Dave Kim', 'viewer', 'dave@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(db, "local", "40-platform", map[string]any{"up": true},
		"then"); err != nil {
		t.Fatal(err)
	}
	return db, f
}

func newPushSite(t *testing.T) pushSite {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	db, f := seedPushForge(t)
	clock := fixedClock{runbooksNow}
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := broker.New(db, clock, key, emptyIssuer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	log := audit.New(db, clock)
	orch := &orchestrator.Orchestrator{DB: db, Audit: log, Forge: f, Broker: b, Clock: clock,
		Runners: outputRunner{}, App: packtest.Example(t),
		Envs: map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: "local"}}}
	t.Cleanup(orch.WaitForApplies)
	server := &Server{Forge: f, Orch: orch, Audit: log, Broker: b,
		Identify: identifyByPassword(orch), SignIn: http.NotFoundHandler(),
		PublicURL: "https://clanker.example"}
	t.Cleanup(server.WaitForBackground)
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	served := httptest.NewServer(handler)
	t.Cleanup(served.Close)
	return pushSite{url: served.URL, server: server, orch: orch}
}

// remote is the address of a repository for git, with the user and the password.
func (s pushSite) remote(user, password, repo string) string {
	address, _ := url.Parse(s.url + "/git/" + repo + ".git")
	if user != "" {
		address.User = url.UserPassword(user, password)
	}
	return address.String()
}

// client runs git in dir and returns its output and whether it succeeded.
func client(t *testing.T, dir string, args ...string) (string, bool) {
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

// mustRun runs git and fails the test when it fails.
func mustRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, ok := client(t, dir, args...)
	if !ok {
		t.Fatalf("git %s: %s", strings.Join(args, " "), out)
	}
	return out
}

// expectRefused runs a push that must fail with the text in the output of git.
func expectRefused(t *testing.T, dir, text string, args ...string) {
	t.Helper()
	out, ok := client(t, dir, args...)
	if ok || !strings.Contains(out, text) {
		t.Fatalf("git %s: %v, want a refusal with %q:\n%s", strings.Join(args, " "), ok, text,
			out)
	}
}

// cloneAs clones the platform repository as a person and sets the value in the file.
func (s pushSite) cloneAs(t *testing.T, user, value string) string {
	t.Helper()
	work := t.TempDir()
	mustRun(t, work, "clone", "--quiet", s.remote(user, "secret-"+user,
		orchestrator.PlatformRepo), "checkout")
	checkout := filepath.Join(work, "checkout")
	change(t, checkout, value, "Run "+value+" replicas")
	return checkout
}

// change commits a new value of the replicas in the checkout.
func change(t *testing.T, checkout, value, message string) {
	t.Helper()
	path := filepath.Join(checkout, pushVars)
	if err := os.WriteFile(path, []byte("api_replicas = "+value+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, checkout, "commit", "--quiet", "-am", message)
}

// workItem returns the work item after the work in the background ended.
func (s pushSite) workItem(t *testing.T, id string) orchestrator.WorkItem {
	t.Helper()
	s.server.WaitForBackground()
	wi, err := s.orch.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return wi
}

// events returns the audit events of a type.
func (s pushSite) events(t *testing.T, eventType string) []audit.Event {
	t.Helper()
	events, err := s.server.Audit.Query(audit.Filter{Types: []string{eventType}})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// expectText fails the test unless the text holds each part.
func expectText(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("no %q in:\n%s", part, text)
		}
	}
}

func TestAPushOfABranchProposeOpensAWorkItemThatWaitsForApproval(t *testing.T) {
	s := newPushSite(t)
	checkout := s.cloneAs(t, "carol", "2")
	out := mustRun(t, checkout, "push", "origin", "HEAD:propose/replicas")
	expectText(t, out, "remote: Proposed as work item WI-0001 with pull request #1",
		"remote: Open it: https://clanker.example/work/WI-0001")
	wi := s.workItem(t, "WI-0001")
	if wi.State != orchestrator.StateAwaitingApproval || wi.Tier != "T2" {
		t.Fatalf("the work item is %s at tier %s", wi.State, wi.Tier)
	}
	pr, err := s.server.Forge.Pull(wi.PRID)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := s.server.Forge.BranchOwner(orchestrator.PlatformRepo, "propose/replicas")
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{pr.Author, pr.Branch, owner}; strings.Join(got, " ") !=
		"carol propose/replicas carol" {
		t.Fatalf("the author, the branch and the owner: %v", got)
	}
	pushed := []string{}
	for _, event := range s.events(t, "git.pushed") {
		pushed = append(pushed, fmt.Sprint(event.Actor, " ", event.Data["action"], " ",
			event.WorkItem))
	}
	if strings.Join(pushed, "; ") != "carol create WI-0001" {
		t.Fatalf("the audit events git.pushed: %v", pushed)
	}
}

func TestOnlyABranchProposeOfAProposalRepositoryTakesAPush(t *testing.T) {
	s := newPushSite(t)
	checkout := s.cloneAs(t, "carol", "2")
	before, _ := s.server.Forge.Head(orchestrator.PlatformRepo, "main")
	hint := "git push origin HEAD:propose/<name>"
	for _, target := range []string{"HEAD:main", "HEAD:upstream",
		"HEAD:platform-update/v2-000000000000", "HEAD:rollback/WI-0001",
		"HEAD:human/replicas", "HEAD:refs/tags/v1"} {
		expectRefused(t, checkout, hint, "push", "origin", target)
	}
	expectRefused(t, checkout, "push one branch at a time", "push", "origin",
		"HEAD:propose/one", "HEAD:propose/two")
	releases := map[string]fs.FS{".": fstest.MapFS{"notes.md": {Data: []byte("Notes\n")}}}
	if err := s.server.Forge.Seed("paperboat", releases, "Seed releases"); err != nil {
		t.Fatal(err)
	}
	mustRun(t, checkout, "remote", "add", "releases", s.remote("carol", "secret-carol",
		"paperboat"))
	expectRefused(t, checkout, "a push changes only the repositories platform-live and "+
		"runbooks", "push", "releases", "HEAD:propose/notes")
	if after, _ := s.server.Forge.Head(orchestrator.PlatformRepo, "main"); after != before {
		t.Fatal("a refused push moved main")
	}
	refused := s.events(t, "git.push_refused")
	if len(refused) != 8 || refused[0].Actor != "carol" {
		t.Fatalf("the audit events git.push_refused: %d, %+v", len(refused), refused)
	}
	items, err := s.orch.List()
	if err != nil || len(items) != 0 {
		t.Fatalf("a refused push opened work: %+v, %v", items, err)
	}
}

func TestOnlyTheOwnerPushesToABranchForcePushesOrRemovesIt(t *testing.T) {
	s := newPushSite(t)
	mine := s.cloneAs(t, "carol", "2")
	mustRun(t, mine, "push", "--quiet", "origin", "HEAD:propose/replicas")
	theirs := s.cloneAs(t, "alice", "3")
	mustRun(t, theirs, "fetch", "--quiet", "origin")
	mustRun(t, theirs, "reset", "--quiet", "--hard", "origin/propose/replicas")
	change(t, theirs, "4", "Run four replicas")
	expectRefused(t, theirs, "propose/replicas belongs to carol", "push", "origin",
		"HEAD:propose/replicas")
	expectRefused(t, theirs, "propose/replicas belongs to carol", "push", "origin",
		":propose/replicas")
	// The owner rewrites the branch: the same work item plans the new commit.
	mustRun(t, mine, "commit", "--quiet", "--amend", "-m", "Run two replicas, reworded")
	mustRun(t, mine, "push", "--quiet", "--force", "origin", "HEAD:propose/replicas")
	if wi := s.workItem(t, "WI-0001"); wi.State != orchestrator.StateAwaitingApproval {
		t.Fatalf("after the force push the work item is %+v", wi)
	}
	head := strings.TrimSpace(mustRun(t, mine, "rev-parse", "HEAD"))
	if wi := s.workItem(t, "WI-0001"); wi.Commit != head {
		t.Fatalf("the work item plans %s, the branch is at %s", wi.Commit, head)
	}
	pushed := s.events(t, "git.pushed")
	if len(pushed) != 2 || pushed[1].Data["action"] != "force" {
		t.Fatalf("the audit events git.pushed: %+v", pushed)
	}
	// The owner removes the branch: the change is withdrawn.
	out := mustRun(t, mine, "push", "origin", ":propose/replicas")
	if !strings.Contains(out, "remote: WI-0001 is withdrawn.") {
		t.Fatalf("the removal says: %s", out)
	}
	if wi := s.workItem(t, "WI-0001"); wi.State != orchestrator.StateRejected {
		t.Fatalf("after the removal the work item is %+v", wi)
	}
}

func TestAPushNeedsACredentialThatWorksAndTheRoleOfAnApprover(t *testing.T) {
	s := newPushSite(t)
	work := t.TempDir()
	// With no credential the forge asks for one, and git has none to give.
	expectRefused(t, work, "could not read Username", "clone", s.remote("", "",
		orchestrator.PlatformRepo), "nobody")
	expectRefused(t, work, "Authentication failed", "clone", s.remote("carol", "revoked",
		orchestrator.PlatformRepo), "revoked")
	viewer := s.cloneAs(t, "dave", "2")
	expectRefused(t, viewer, "dave has role viewer; a push needs one of: approver, admin",
		"push", "origin", "HEAD:propose/replicas")
	if _, err := s.orch.Get("WI-0001"); err == nil {
		t.Fatal("a refused push opened a work item")
	}
}

func TestWithASignInOnlyAPushOpensAPullRequest(t *testing.T) {
	s := newPushSite(t)
	request, err := http.NewRequest(http.MethodPost, s.url+"/api/v1/forge/pulls",
		strings.NewReader(`{"branch":"propose/replicas","title":"x","env":"local"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth("carol", "secret-carol")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /forge/pulls with a sign-in answered %d", response.StatusCode)
	}
	if _, err := s.orch.Get("WI-0001"); err == nil {
		t.Fatal("the refused request opened a work item")
	}
}

// cloneRunbooks clones the runbooks repository as a person and writes the approval
// settings in a commit.
func (s pushSite) cloneRunbooks(t *testing.T, user, settings string) string {
	t.Helper()
	work := t.TempDir()
	mustRun(t, work, "clone", "--quiet", s.remote(user, "secret-"+user,
		orchestrator.RunbooksRepo), "runbooks")
	checkout := filepath.Join(work, "runbooks")
	path := filepath.Join(checkout, "policy", "approvals.json")
	if err := os.WriteFile(path, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, checkout, "commit", "--quiet", "-am", "Change the approval settings")
	return checkout
}

func TestAPushOfAPolicyChangeOpensAWorkItemAndMainOfRunbooksIsRefused(t *testing.T) {
	s := newPushSite(t)
	before, _ := s.server.Forge.Head(orchestrator.RunbooksRepo, "main")
	checkout := s.cloneRunbooks(t, "carol", `{"t3_approvers": 1}`+"\n")
	expectRefused(t, checkout, "git push origin HEAD:propose/<name>", "push", "origin",
		"HEAD:main")
	if after, _ := s.server.Forge.Head(orchestrator.RunbooksRepo, "main"); after != before {
		t.Fatal("a refused push moved main of the runbooks repository")
	}
	out := mustRun(t, checkout, "push", "origin", "HEAD:propose/one-approver")
	expectText(t, out, "remote: Proposed as work item WI-0001 with pull request #1. It "+
		"checks the files now")
	wi := s.workItem(t, "WI-0001")
	if wi.Kind != orchestrator.KindRunbooksChange ||
		wi.State != orchestrator.StateAwaitingApproval || len(wi.Layers) != 0 {
		t.Fatalf("the work item is %+v", wi)
	}
	pr, err := s.server.Forge.Pull(wi.PRID)
	if err != nil || pr.Repo != orchestrator.RunbooksRepo || pr.Author != "carol" {
		t.Fatalf("the pull request is %+v: %v", pr, err)
	}
}

func TestAPushOfApprovalSettingsThatAreNotValidSaysWhy(t *testing.T) {
	s := newPushSite(t)
	checkout := s.cloneRunbooks(t, "carol", `{"t3_approvers": 3}`+"\n")
	out := mustRun(t, checkout, "push", "origin", "HEAD:propose/three")
	expectText(t, out, "remote: The files of the branch do not pass the checks: "+
		"policy/approvals.json")
	if wi := s.workItem(t, "WI-0001"); wi.State != orchestrator.StateChangesRequested {
		t.Fatalf("the work item is %+v", wi)
	}
}
