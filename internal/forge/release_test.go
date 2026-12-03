package forge

import (
	"database/sql"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

const (
	clusterModule = "platform/modules/aws/cluster/main.tf"
	readme        = "platform/README.md"
)

// releaseFiles are the files of the first release of the tests.
var releaseFiles = map[string]string{
	"modules/aws/cluster/main.tf":   "resource \"a\" {}\nresource \"b\" {}\nresource \"c\" {}\n",
	"stacks/aws/20-cluster/main.tf": "module \"cluster\" {}\n",
	"README.md":                     "Platform\n",
}

// release returns the sources of a release: the files of the first release with the given
// files in place of those of the same name. An empty content removes the file.
func release(changes map[string]string) map[string]fs.FS {
	files := maps.Clone(releaseFiles)
	maps.Copy(files, changes)
	tree := fstest.MapFS{}
	for name, content := range files {
		if content != "" {
			tree[name] = &fstest.MapFile{Data: []byte(content), Mode: 0o644}
		}
	}
	return map[string]fs.FS{"platform": tree}
}

// newForge returns a forge on db with a clock that moves one minute at each commit, as a
// new start of the core makes one.
func newForge(db *sql.DB) *Forge {
	f := New(db)
	clock := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	f.Now = func() time.Time {
		clock = clock.Add(time.Minute)
		return clock
	}
	return f
}

// firstRelease returns a forge with the platform repository of the first release.
func firstRelease(t *testing.T) (*Forge, *sql.DB) {
	t.Helper()
	db := storetest.Open(t)
	f := newForge(db)
	if err := f.SeedRelease(repo, release(nil), "Seed the first release"); err != nil {
		t.Fatal(err)
	}
	return f, db
}

// handChange merges a change on main, as an approved pull request does.
func handChange(t *testing.T, f *Forge, branch string, files map[string]string) {
	t.Helper()
	commit(t, f, branch, files)
	if _, err := f.Merge(repo, branch, "alice", "Merge "+branch); err != nil {
		t.Fatal(err)
	}
}

func prepare(t *testing.T, f *Forge, name string, changes map[string]string) (Proposal, bool) {
	t.Helper()
	p, found, err := f.PrepareRelease(repo, release(changes), name)
	if err != nil {
		t.Fatal(err)
	}
	return p, found
}

func parents(t *testing.T, f *Forge, ref string) []string {
	t.Helper()
	s, err := f.storage(repo)
	if err != nil {
		t.Fatal(err)
	}
	repository, err := open(s)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := commitAt(repository, repo, ref)
	if err != nil {
		t.Fatal(err)
	}
	hashes := []string{}
	for _, hash := range commit.ParentHashes {
		hashes = append(hashes, hash.String())
	}
	return hashes
}

func head(t *testing.T, f *Forge, ref string) string {
	t.Helper()
	hash, err := f.Head(repo, ref)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func openPull(t *testing.T, f *Forge, p Proposal) PullRequest {
	t.Helper()
	pr, err := f.OpenPull(PullRequest{Repo: repo, Branch: p.Branch, Title: "Release " + p.Release,
		Author: ReleaseAuthor}, "2026-12-02T12:00:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

func TestTheFirstStartSeedsMainAndUpstreamAtOneCommitAndARestartProposesNothing(t *testing.T) {
	f, db := firstRelease(t)
	seed := head(t, f, "main")
	if got := head(t, f, UpstreamBranch); got != seed {
		t.Fatalf("upstream = %s, want the seed %s", got, seed)
	}
	// A restart with the same files: a new forge, as a new process has.
	again := newForge(db)
	if err := again.SeedRelease(repo, release(nil), "Seed again"); err != nil {
		t.Fatal(err)
	}
	if p, found := prepare(t, again, "v1", nil); found {
		t.Fatalf("the same release proposed %+v", p)
	}
	branches, err := again.Branches(repo)
	if err != nil || !slices.Equal(branches, []string{"main", UpstreamBranch}) {
		t.Fatalf("branches = %v, %v", branches, err)
	}
	if head(t, again, UpstreamBranch) != seed || head(t, again, "main") != seed {
		t.Fatal("a restart with the same release moved a branch")
	}
}

func TestANewReleaseIsMergedWithMainAndKeepsTheChangesOnMain(t *testing.T) {
	f, _ := firstRelease(t)
	seed := head(t, f, "main")
	handChange(t, f, "hand", map[string]string{readme: "Platform of the team\n"})
	main := head(t, f, "main")
	changed := "resource \"a\" {}\nresource \"b\" { fixed = true }\nresource \"c\" {}\n"
	p, found := prepare(t, f, "v2", map[string]string{"modules/aws/cluster/main.tf": changed})
	if !found {
		t.Fatal("the new release proposed nothing")
	}
	imported := head(t, f, UpstreamBranch)
	if got := parents(t, f, UpstreamBranch); !slices.Equal(got, []string{seed}) {
		t.Fatalf("the release on upstream has the parents %v, want the seed", got)
	}
	if want := "platform-update/v2-" + imported[:12]; p.Branch != want {
		t.Fatalf("branch = %s, want %s", p.Branch, want)
	}
	if p.Main != main || head(t, f, p.Branch) != p.Head ||
		!slices.Equal(parents(t, f, p.Branch), []string{main, imported}) {
		t.Fatalf("proposal %+v: the branch must be the merge of main and the release", p)
	}
	if !slices.Equal(p.Paths, []string{clusterModule}) || len(p.Conflicts) != 0 {
		t.Fatalf("paths %v, conflicts %v", p.Paths, p.Conflicts)
	}
	if read(t, f, p.Branch, readme) != "Platform of the team\n" ||
		read(t, f, p.Branch, clusterModule) != changed {
		t.Fatal("the branch must have the change on main and the change of the release")
	}
	if head(t, f, "main") != main {
		t.Fatal("the proposal moved main")
	}
	pr := openPull(t, f, p)
	paths, err := f.ChangedPaths(repo, pr.BaseCommit, pr.HeadCommit)
	if err != nil || !slices.Equal(paths, p.Paths) {
		t.Fatalf("the pull request changes %v, %v; want %v", paths, err, p.Paths)
	}
}

// The rules of drift of an environment (platform/drift/<env>.json) are only on main: no
// release has them. A release must leave them as they are, so that no update of the
// platform code removes a delegation without its own review.
func TestANewReleaseKeepsTheRulesOfDriftOfMain(t *testing.T) {
	f, _ := firstRelease(t)
	const rules = "platform/drift/prod.json"
	text := `{"delegate": [{"owner": "kyverno", "labels": ["team"]}]}` + "\n"
	handChange(t, f, "delegate", map[string]string{rules: text})
	p, found := prepare(t, f, "v2", map[string]string{"README.md": "Platform v2\n"})
	if !found {
		t.Fatal("the new release proposed nothing")
	}
	if slices.Contains(p.Paths, rules) || read(t, f, p.Branch, rules) != text {
		t.Fatalf("the release changes the rules of drift: paths %v", p.Paths)
	}
}

func TestAReleaseIsProposedOnceAlsoWhenItsPullRequestWasClosed(t *testing.T) {
	f, db := firstRelease(t)
	changes := map[string]string{"README.md": "Platform 2\n"}
	p, found := prepare(t, f, "v2", changes)
	if !found {
		t.Fatal("the new release proposed nothing")
	}
	pr := openPull(t, f, p)
	upstream := head(t, f, UpstreamBranch)
	// A restart while the pull request is open, then after it was closed.
	if _, found := prepare(t, newForge(db), "v2", changes); found {
		t.Fatal("a restart proposed the open release again")
	}
	if err := f.ClosePull(pr.ID); err != nil {
		t.Fatal(err)
	}
	if _, found := prepare(t, newForge(db), "v2", changes); found {
		t.Fatal("a restart proposed the closed release again")
	}
	if head(t, f, UpstreamBranch) != upstream {
		t.Fatal("a restart with the same release moved upstream")
	}
}

func TestAStartThatStoppedBeforeThePullRequestProposesAtTheNextStart(t *testing.T) {
	f, db := firstRelease(t)
	changes := map[string]string{"README.md": "Platform 2\n"}
	first, found := prepare(t, f, "v2", changes)
	if !found {
		t.Fatal("the new release proposed nothing")
	}
	upstream := head(t, f, UpstreamBranch)
	again, found := prepare(t, newForge(db), "v2", changes)
	if !found || again.Branch != first.Branch || !slices.Equal(again.Paths, first.Paths) {
		t.Fatalf("the next start proposed %+v, %v; want the branch %s", again, found,
			first.Branch)
	}
	if head(t, f, UpstreamBranch) != upstream {
		t.Fatal("the next start imported the release a second time")
	}
}

func TestAConflictKeepsTheVersionOfMainAndNamesTheFile(t *testing.T) {
	f, _ := firstRelease(t)
	onMain := "resource \"a\" {}\nresource \"b\" { size = 2 }\nresource \"c\" {}\n"
	handChange(t, f, "hand", map[string]string{clusterModule: onMain})
	p, found := prepare(t, f, "v2", map[string]string{
		"modules/aws/cluster/main.tf": "resource \"a\" {}\nresource \"b\" { size = 3 }\n" +
			"resource \"c\" {}\n",
		"modules/aws/cluster/outputs.tf": "output \"id\" {}\n"})
	if !found {
		t.Fatal("the new release proposed nothing")
	}
	if !slices.Equal(p.Conflicts, []string{clusterModule}) {
		t.Fatalf("conflicts = %v, want %s", p.Conflicts, clusterModule)
	}
	if got := read(t, f, p.Branch, clusterModule); got != onMain {
		t.Fatalf("the branch has %q, want the version of main", got)
	}
	if !slices.Equal(p.Paths, []string{"platform/modules/aws/cluster/outputs.tf"}) {
		t.Fatalf("paths = %v, want only the file that merged", p.Paths)
	}
}

func TestAnInstallSeededBeforeUpstreamExistedMergesFromItsSeed(t *testing.T) {
	db := storetest.Open(t)
	f := newForge(db)
	if err := f.Seed(repo, release(nil), "Seed the first release"); err != nil {
		t.Fatal(err)
	}
	seed := head(t, f, "main")
	handChange(t, f, "hand", map[string]string{readme: "Platform of the team\n"})
	// A start with the files of the first release gives the repository the branch upstream
	// at the seed, and proposes nothing.
	if err := f.SeedRelease(repo, release(nil), "Seed"); err != nil {
		t.Fatal(err)
	}
	if p, found := prepare(t, f, "v1", nil); found {
		t.Fatalf("the first release proposed %+v", p)
	}
	if got := head(t, f, UpstreamBranch); got != seed {
		t.Fatalf("upstream = %s, want the seed %s", got, seed)
	}
	p, found := prepare(t, f, "v2", map[string]string{
		"stacks/aws/20-cluster/main.tf": "module \"cluster\" { v = 2 }\n"})
	if !found {
		t.Fatal("the new release proposed nothing")
	}
	if read(t, f, p.Branch, readme) != "Platform of the team\n" || len(p.Conflicts) != 0 ||
		!slices.Equal(p.Paths, []string{"platform/stacks/aws/20-cluster/main.tf"}) {
		t.Fatalf("proposal %+v: the change on main must stay and only the release must change",
			p)
	}
}

func TestTheNextReleaseStartsFromTheLastReleaseThatMerged(t *testing.T) {
	f, _ := firstRelease(t)
	two := map[string]string{"README.md": "Platform 2\n"}
	p, _ := prepare(t, f, "v2", two)
	pr := openPull(t, f, p)
	if _, err := f.MergePull(pr.ID, p.Head, "orchestrator", "2026-12-02T13:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	three := maps.Clone(two)
	three["stacks/aws/20-cluster/main.tf"] = "module \"cluster\" { v = 3 }\n"
	next, found := prepare(t, f, "v3", three)
	if !found || !slices.Equal(next.Paths, []string{"platform/stacks/aws/20-cluster/main.tf"}) {
		t.Fatalf("release 3 proposed %v, %v; want only its own change", next.Paths, found)
	}
}

func TestTheNextReleaseBringsTheChangesOfAClosedRelease(t *testing.T) {
	f, _ := firstRelease(t)
	two := map[string]string{"README.md": "Platform 2\n"}
	p, _ := prepare(t, f, "v2", two)
	if err := f.ClosePull(openPull(t, f, p).ID); err != nil {
		t.Fatal(err)
	}
	three := maps.Clone(two)
	three["stacks/aws/20-cluster/main.tf"] = "module \"cluster\" { v = 3 }\n"
	next, found := prepare(t, f, "v3", three)
	want := []string{readme, "platform/stacks/aws/20-cluster/main.tf"}
	if !found || !slices.Equal(next.Paths, want) {
		t.Fatalf("release 3 proposed %v, %v; want %v", next.Paths, found, want)
	}
}

func TestAReleaseNameBecomesAPartOfABranchName(t *testing.T) {
	cases := map[string]string{"v0.5.0-3-gabc1234-dirty": "v0.5.0-3-gabc1234-dirty",
		"dev": "dev", "a b/c..d": "a-b-c.d", "...": "release", "": "release", "-x.": "x"}
	for name, want := range cases {
		if got := refName(name); got != want {
			t.Errorf("refName(%q) = %q, want %q", name, got, want)
		}
		if strings.Contains(refName(name), "..") {
			t.Errorf("refName(%q) has two dots in a row", name)
		}
	}
}
