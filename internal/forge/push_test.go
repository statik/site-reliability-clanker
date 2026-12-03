package forge

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// pushClient runs git in dir and returns its output and whether it succeeded.
func pushClient(t *testing.T, dir string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=carol",
		"GIT_AUTHOR_EMAIL=carol@example.com", "GIT_COMMITTER_NAME=carol",
		"GIT_COMMITTER_EMAIL=carol@example.com")
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// recorder is a Receiver that records each push and answers with result. It stores a push
// unless result refuses it.
type recorder struct {
	mu     sync.Mutex
	pushes []Push
	result PushResult
}

func (r *recorder) receive(_ *http.Request, push Push, store func() error) PushResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pushes = append(r.pushes, push)
	if r.result.Refused != "" {
		return r.result
	}
	if err := store(); err != nil {
		return PushResult{Refused: err.Error()}
	}
	return r.result
}

// pushSetup serves the seeded forge with the receiver and returns a clone of it.
func pushSetup(t *testing.T, receive Receiver) (*Forge, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	f, _ := seeded(t)
	handler, err := f.HTTPHandler("/git/", receive)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	work := t.TempDir()
	if out, ok := pushClient(t, work, "clone", "--quiet", server.URL+"/git/"+repo+".git",
		"checkout"); !ok {
		t.Fatalf("clone: %s", out)
	}
	checkout := filepath.Join(work, "checkout")
	if err := os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("a note\n"),
		0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"checkout", "--quiet", "-b", "propose/notes"},
		{"add", "notes.txt"}, {"commit", "--quiet", "-m", "Add a note"}} {
		if out, ok := pushClient(t, checkout, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	return f, checkout
}

// expectOutput fails the test unless git ended as ok wants and printed each text.
func expectOutput(t *testing.T, out string, ok, wantOK bool, texts ...string) {
	t.Helper()
	if ok != wantOK {
		t.Fatalf("git succeeded: %v, want %v:\n%s", ok, wantOK, out)
	}
	for _, text := range texts {
		if !strings.Contains(out, text) {
			t.Fatalf("git printed no %q:\n%s", text, out)
		}
	}
}

// mustNot fails the test on an error.
func mustNot(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// expectHead fails the test unless the branch is at the commit.
func expectHead(t *testing.T, f *Forge, branch, want string) {
	t.Helper()
	got, err := f.Head(repo, branch)
	mustNot(t, err)
	if got != strings.TrimSpace(want) {
		t.Fatalf("%s is at %s, want %s", branch, got, want)
	}
}

func TestTheForgeShowsTheMessagesOfAPushAndTheReceiverSeesItsReference(t *testing.T) {
	r := &recorder{result: PushResult{Messages: []string{"Proposed as work item WI-0001.",
		"Open it: https://clanker.example/work/WI-0001"}}}
	f, checkout := pushSetup(t, r.receive)
	out, ok := pushClient(t, checkout, "push", "origin", "propose/notes")
	expectOutput(t, out, ok, true, "remote: Proposed as work item WI-0001.",
		"remote: Open it: https://clanker.example/work/WI-0001")
	head, _ := pushClient(t, checkout, "rev-parse", "HEAD")
	expectHead(t, f, "propose/notes", head)
	if len(r.pushes) != 1 || r.pushes[0].Repo != repo {
		t.Fatalf("the receiver saw %+v", r.pushes)
	}
	want := []RefUpdate{{Ref: "refs/heads/propose/notes", Old: plumbing.ZeroHash.String(),
		New: strings.TrimSpace(head)}}
	if !slices.Equal(r.pushes[0].Updates, want) {
		t.Fatalf("the updates are %+v, want %+v", r.pushes[0].Updates, want)
	}
	update := want[0]
	branch, isBranch := update.Branch()
	if got := []bool{isBranch, branch == "propose/notes", update.Creates(),
		update.Deletes()}; !slices.Equal(got, []bool{true, true, true, false}) {
		t.Fatalf("the branch, the creation and the removal: %v", got)
	}
}

func TestARefusedPushShowsTheReasonAndStoresNothing(t *testing.T) {
	r := &recorder{result: PushResult{Refused: "propose/notes belongs to bob, and only its\n" +
		"owner pushes to it"}}
	f, checkout := pushSetup(t, r.receive)
	out, ok := pushClient(t, checkout, "push", "origin", "propose/notes")
	if ok || !strings.Contains(out, "[remote rejected]") ||
		!strings.Contains(out, "(propose/notes belongs to bob, and only its owner pushes to it)") {
		t.Fatalf("the refused push: %v\n%s", ok, out)
	}
	branches, err := f.Branches(repo)
	if err != nil || slices.Contains(branches, "propose/notes") {
		t.Fatalf("a refused push made the branch: %v, %v", branches, err)
	}
}

func TestTheDemoRefusesMainWithAReasonThatGitShows(t *testing.T) {
	f, checkout := pushSetup(t, nil)
	before, _ := f.Head(repo, "main")
	out, ok := pushClient(t, checkout, "push", "origin", "HEAD:main")
	if ok || !strings.Contains(out, "the branch main changes only through a pull request") {
		t.Fatalf("the push to main: %v\n%s", ok, out)
	}
	if after, _ := f.Head(repo, "main"); after != before {
		t.Fatalf("a refused push moved main from %s to %s", before, after)
	}
	// The demo stores another branch, and a push can remove it.
	if out, ok := pushClient(t, checkout, "push", "--quiet", "origin", "propose/notes"); !ok {
		t.Fatalf("the push of a branch: %s", out)
	}
	if out, ok := pushClient(t, checkout, "push", "--quiet", "origin", ":propose/notes"); !ok {
		t.Fatalf("the removal of a branch: %s", out)
	}
	if branches, _ := f.Branches(repo); slices.Contains(branches, "propose/notes") {
		t.Fatalf("the removed branch is still there: %v", branches)
	}
}

func TestAPushMovesABranchOnlyFromTheCommitThatTheClientSaw(t *testing.T) {
	f, _ := seeded(t)
	first := commit(t, f, "propose/notes", map[string]string{"a.txt": "one\n"})
	second := commit(t, f, "propose/notes", map[string]string{"a.txt": "two\n"})
	main, _ := f.Head(repo, "main")
	zero := plumbing.ZeroHash.String()
	stale := []RefUpdate{
		// The client saw the first commit; the branch is at the second one now.
		{Ref: "refs/heads/propose/notes", Old: first, New: main},
		// The client thinks that the branch is new.
		{Ref: "refs/heads/propose/notes", Old: zero, New: main},
		// The client removes a branch that moved.
		{Ref: "refs/heads/propose/notes", Old: first, New: zero},
		// The client moves a branch that does not exist.
		{Ref: "refs/heads/propose/other", Old: first, New: main},
	}
	for _, update := range stale {
		if err := f.storePush(repo, strings.NewReader(""), []RefUpdate{update}); !errors.Is(err,
			ErrPushStale) {
			t.Errorf("%+v: error = %v, want ErrPushStale", update, err)
		}
	}
	if head, _ := f.Head(repo, "propose/notes"); head != second {
		t.Fatalf("a stale push moved the branch to %s", head)
	}
	missing := RefUpdate{Ref: "refs/heads/propose/new", Old: zero,
		New: strings.Repeat("ab", 20)}
	if err := f.storePush(repo, strings.NewReader(""), []RefUpdate{missing}); err == nil ||
		!strings.Contains(err.Error(), "has no commit") {
		t.Errorf("a branch at a commit that the push did not bring: %v", err)
	}
	remove := RefUpdate{Ref: "refs/heads/propose/notes", Old: second, New: zero}
	if err := f.storePush(repo, strings.NewReader(""), []RefUpdate{remove}); err != nil {
		t.Fatalf("the removal from the commit that the client saw: %v", err)
	}
}

// expectOwner fails the test unless the owner of the branch is want.
func expectOwner(t *testing.T, f *Forge, want string) {
	t.Helper()
	owner, err := f.BranchOwner(repo, "propose/notes")
	mustNot(t, err)
	if owner != want {
		t.Fatalf("the owner = %q, want %q", owner, want)
	}
}

func TestTheForgeRecordsTheOwnerOfABranch(t *testing.T) {
	f, _ := seeded(t)
	expectOwner(t, f, "")
	for _, owner := range []string{"carol", "alice"} {
		mustNot(t, f.SetBranchOwner(repo, "propose/notes", owner, "now"))
		expectOwner(t, f, owner)
	}
	mustNot(t, f.SetBranchOwner(repo, "propose/notes", "", ""))
	expectOwner(t, f, "")
}

// notesPull is a forge with a branch propose/notes that adds a file, and its pull request.
func notesPull(t *testing.T) (*Forge, PullRequest) {
	t.Helper()
	f, _ := seeded(t)
	commit(t, f, "propose/notes", map[string]string{"notes.txt": "a note\n"})
	pr, err := f.OpenPull(PullRequest{Repo: repo, Branch: "propose/notes", Title: "Notes",
		Author: "carol"}, "now")
	mustNot(t, err)
	return f, pr
}

// expectConflicts fails the test unless the branch conflicts with main in the paths.
func expectConflicts(t *testing.T, f *Forge, want ...string) {
	t.Helper()
	paths, err := f.Conflicts(repo, "propose/notes")
	mustNot(t, err)
	if !slices.Equal(paths, want) {
		t.Fatalf("the conflicts = %v, want %v", paths, want)
	}
}

func TestAPullRequestIsBroughtUpToDateWithMain(t *testing.T) {
	f, pr := notesPull(t)
	expectConflicts(t, f)
	// main moves after the branch started, in another file.
	commit(t, f, "main", map[string]string{"other.txt": "other\n"})
	updated, err := f.UpdatePull(pr.ID, "clanker-orchestrator")
	mustNot(t, err)
	main, _ := f.Head(repo, "main")
	if updated.BaseCommit != main {
		t.Fatalf("the base of the pull request is %s, want main at %s", updated.BaseCommit, main)
	}
	for path, want := range map[string]string{"other.txt": "other\n", "notes.txt": "a note\n"} {
		if got := read(t, f, updated.HeadCommit, path); got != want {
			t.Fatalf("%s of the new head is %q, want %q", path, got, want)
		}
	}
	forward, err := f.FastForward(repo, pr.HeadCommit, updated.HeadCommit)
	mustNot(t, err)
	if !forward {
		t.Fatal("the merge of main is not a fast forward of the branch")
	}
}

func TestAConflictWithMainWritesNothingAndIsAConflictError(t *testing.T) {
	f, pr := notesPull(t)
	commit(t, f, "main", map[string]string{"notes.txt": "the note of main\n"})
	commit(t, f, "propose/notes", map[string]string{"notes.txt": "the note of the branch\n"})
	head, _ := f.Head(repo, "propose/notes")
	expectConflicts(t, f, "notes.txt")
	expectHead(t, f, "propose/notes", head)
	var conflict *ConflictError
	if _, err := f.UpdatePull(pr.ID, "clanker-orchestrator"); !errors.As(err, &conflict) {
		t.Fatalf("the update of a branch that conflicts: %v", err)
	}
	main, _ := f.Head(repo, "main")
	forward, err := f.FastForward(repo, head, main)
	mustNot(t, err)
	if forward {
		t.Fatal("main is a fast forward of the branch")
	}
}

func TestOpenPullForFindsTheNewestOpenPullRequestOfABranch(t *testing.T) {
	f, _ := seeded(t)
	commit(t, f, "propose/notes", map[string]string{"notes.txt": "a note\n"})
	_, found, err := f.OpenPullFor(repo, "propose/notes")
	mustNot(t, err)
	if found {
		t.Fatal("a branch with no pull request has one")
	}
	first, err := f.OpenPull(PullRequest{Repo: repo, Branch: "propose/notes", Title: "One"}, "now")
	mustNot(t, err)
	mustNot(t, f.ClosePull(first.ID))
	second, err := f.OpenPull(PullRequest{Repo: repo, Branch: "propose/notes", Title: "Two"}, "now")
	mustNot(t, err)
	got, found, err := f.OpenPullFor(repo, "propose/notes")
	mustNot(t, err)
	if !found || got.ID != second.ID {
		t.Fatalf("the open pull request = %+v, %v; want #%d", got, found, second.ID)
	}
}
