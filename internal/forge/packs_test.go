package forge

import (
	"errors"
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
)

// The addition of a pack merges its files on main and records the release tree with them on
// upstream. The next start with the same release proposes nothing, and the next release
// merges its change of the files of the pack into main with no conflict.
func TestARecordedReleaseTreeProposesNothingAndMergesTheNextRelease(t *testing.T) {
	f, _ := firstRelease(t)
	pack := map[string]string{"stacks/aws/50-app/app-coder.tf": "module \"app_coder\" {}\n"}
	handChange(t, f, "add-coder", map[string]string{
		"platform/stacks/aws/50-app/app-coder.tf": "module \"app_coder\" {}\n"})
	if err := f.RecordRelease(repo, release(pack), "v1"); err != nil {
		t.Fatal(err)
	}
	if read(t, f, UpstreamBranch, "platform/stacks/aws/50-app/app-coder.tf") == "" {
		t.Fatal("upstream has no file of the added pack")
	}
	if p, found := prepare(t, f, "v1", pack); found {
		t.Fatalf("a start after the addition proposed %+v", p)
	}
	newer := map[string]string{"stacks/aws/50-app/app-coder.tf": "module \"app_coder\" {\n}\n"}
	p, found := prepare(t, f, "v2", newer)
	if !found || len(p.Conflicts) != 0 || len(p.Paths) != 1 ||
		read(t, f, p.Branch, "platform/stacks/aws/50-app/app-coder.tf") !=
			"module \"app_coder\" {\n}\n" {
		t.Fatalf("the next release: %+v, %t", p, found)
	}
}

const (
	hookPath = "apps/connect-vm/host/after-start.sh"
	confPath = "apps/connect-vm/host/connect.gcfg"
	confText = "[Server]\nAddress = \"\"\n"
)

// The versions of the executable hook of the pack in the tests. Each release changes the
// third line. The fourth line keeps the lines around it apart, so that a person's edit of
// the fifth line combines with a change of the release.
const (
	hookA = "#!/bin/sh\nset -eu\necho start\nwait_for_port\necho ready\n"
	hookB = "#!/bin/sh\nset -eu\necho start --licence\nwait_for_port\necho ready\n"
	hookC = "#!/bin/sh\nset -eu\necho start --licence --trial\nwait_for_port\necho ready\n"
)

// packRelease returns the sources of a release with the pack installed: the files of the
// first release with the changes, and the files of the pack below apps/, with the hook
// executable as the source files of the core have it. An empty hook leaves the pack out.
func packRelease(changes map[string]string, hook string) map[string]fs.FS {
	sources := release(changes)
	if hook != "" {
		sources["apps/connect-vm/host"] = fstest.MapFS{
			"after-start.sh": &fstest.MapFile{Data: []byte(hook), Mode: 0o755},
			"connect.gcfg":   &fstest.MapFile{Data: []byte(confText), Mode: 0o644}}
	}
	return sources
}

// mergePull opens a pull request of the branch and merges it, as an approved work item does.
func mergePull(t *testing.T, f *Forge, branch, title string) {
	t.Helper()
	pr, err := f.OpenPull(PullRequest{Repo: repo, Branch: branch, Title: title,
		Author: "clanker-packs"}, "2026-12-02T12:00:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.MergePull(pr.ID, pr.HeadCommit, "orchestrator",
		"2026-12-02T12:30:00.000Z"); err != nil {
		t.Fatal(err)
	}
}

// addPack adds the pack under a release as the core does. The pull request of the addition
// writes the files of the pack through Commit, which stores each new file without the
// executable bit. When it merges, RecordRelease commits the release tree with the pack on
// upstream: the release that runs, with the changes to the first release.
func addPack(t *testing.T, f *Forge, name, hook string, changes map[string]string) {
	t.Helper()
	branch := "pack-add/connect-vm-" + refName(name)
	if _, err := f.Commit(CommitRequest{Repo: repo, Branch: branch, Base: "main",
		Author: "clanker-packs", Message: "Add Posit Connect VM",
		Files: map[string]string{hookPath: hook, confPath: confText}}); err != nil {
		t.Fatal(err)
	}
	mergePull(t, f, branch, "Add Posit Connect VM")
	if err := f.RecordRelease(repo, packRelease(changes, hook), name); err != nil {
		t.Fatal(err)
	}
}

func prepareWith(t *testing.T, f *Forge, name string, sources map[string]fs.FS) (Proposal,
	bool) {
	t.Helper()
	p, found, err := f.PrepareRelease(repo, sources, name)
	if err != nil {
		t.Fatal(err)
	}
	return p, found
}

// filesOf returns the files of the commit at ref.
func filesOf(t *testing.T, f *Forge, ref string) map[string]file {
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
	files, err := filesAt(commit)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// messages returns the subjects of the commits of ref along the first parents, newest
// first.
func messages(t *testing.T, f *Forge, ref string) []string {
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
	subjects := []string{}
	for {
		subjects = append(subjects, commit.Message[:len(commit.Message)-1])
		if commit.NumParents() == 0 {
			return subjects
		}
		if commit, err = commit.Parent(0); err != nil {
			t.Fatal(err)
		}
	}
}

// wantHook fails unless the hook at ref has the content.
func wantHook(t *testing.T, f *Forge, ref, content string) {
	t.Helper()
	if got := read(t, f, ref, hookPath); got != content {
		t.Fatalf("the hook on %s is %q, want %q", ref, got, content)
	}
}

func TestAPackFileThatTheNextReleaseChangesTakesTheNewVersion(t *testing.T) {
	f, _ := firstRelease(t)
	addPack(t, f, "A", hookA, nil)
	if mode := filesOf(t, f, "main")[hookPath].Mode; mode != filemode.Regular {
		t.Fatalf("the addition wrote the hook with the mode %v: the test needs the mode that "+
			"Commit gives a new file", mode)
	}
	if p, found := prepareWith(t, f, "A", packRelease(nil, hookA)); found {
		t.Fatalf("a start with the same release after the addition proposed %+v", p)
	}
	p, found := prepareWith(t, f, "B", packRelease(nil, hookB))
	if !found || len(p.Conflicts) != 0 || !slices.Equal(p.Paths, []string{hookPath}) {
		t.Fatalf("release B proposed %+v, %t; want the hook only, with no conflict", p, found)
	}
	wantHook(t, f, p.Branch, hookB)
	if read(t, f, p.Branch, confPath) != confText {
		t.Fatal("the merge changed the file of the pack that the release did not change")
	}
}

func TestAPersonsEditOfAPackFileThatTheReleaseAlsoChangesConflicts(t *testing.T) {
	f, _ := firstRelease(t)
	addPack(t, f, "A", hookA, nil)
	edited := "#!/bin/sh\nset -eu\necho start --debug\nwait_for_port\necho ready\n"
	handChange(t, f, "edit-hook", map[string]string{hookPath: edited})
	p, found := prepareWith(t, f, "B", packRelease(nil, hookB))
	if !found || !slices.Equal(p.Conflicts, []string{hookPath}) {
		t.Fatalf("release B proposed %+v, %t; want the conflict of the hook", p, found)
	}
	if got := read(t, f, p.Branch, hookPath); got != edited {
		t.Fatalf("the branch has %q, want the version of main", got)
	}
}

// The addition wrote the hook without the executable bit. A person's edit of another line
// and the change of the release combine: the mode that nobody chose is no conflict.
func TestAPersonsEditBesideTheChangeOfTheReleaseMerges(t *testing.T) {
	f, _ := firstRelease(t)
	addPack(t, f, "A", hookA, nil)
	handChange(t, f, "edit-hook", map[string]string{
		hookPath: "#!/bin/sh\nset -eu\necho start\nwait_for_port\necho ready now\n"})
	p, found := prepareWith(t, f, "B", packRelease(nil, hookB))
	if !found || len(p.Conflicts) != 0 {
		t.Fatalf("release B proposed %+v, %t; want no conflict", p, found)
	}
	want := "#!/bin/sh\nset -eu\necho start --licence\nwait_for_port\necho ready now\n"
	if got := read(t, f, p.Branch, hookPath); got != want {
		t.Fatalf("the branch has %q, want %q", got, want)
	}
}

// staleUpdate imports a release on upstream and gives its pull request the merge that the
// forge made before the fix of #395: the files of the release, with the copy of main of
// each file in kept. The pull request reports those files as conflicts.
func staleUpdate(t *testing.T, f *Forge, name string, sources map[string]fs.FS,
	kept ...string) PullRequest {
	t.Helper()
	p, found := prepareWith(t, f, name, sources)
	if !found {
		t.Fatalf("release %s proposed nothing", name)
	}
	files, main := filesOf(t, f, p.Branch), filesOf(t, f, "main")
	for _, path := range kept {
		files[path] = main[path]
	}
	s, err := f.storage(repo)
	if err != nil {
		t.Fatal(err)
	}
	merge, err := f.writeCommit(s, files, ReleaseAuthor, "Merge release "+name+" into main",
		plumbing.NewHash(p.Main), plumbing.NewHash(head(t, f, UpstreamBranch)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetReference(plumbing.NewHashReference(branchRef(p.Branch), merge)); err != nil {
		t.Fatal(err)
	}
	pr, err := f.OpenPull(PullRequest{Repo: repo, Branch: p.Branch,
		Title:  "Update the platform code to release " + name + " (1 file conflicts)",
		Author: ReleaseAuthor}, "2026-12-02T13:00:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

// The live forge: the pack was added under v0.4.0-155, and the update to v0.4.0-160 kept
// the copy of main of the hook as a conflict. The next update brings the newest hook with
// no conflict, whether the pull request of v0.4.0-160 is still open, was closed or was
// merged, and whether the next release changes the hook again or not.
func TestTheNextUpdateRepairsAPackFileThatAnEarlierUpdateKept(t *testing.T) {
	for _, state := range []string{"open", "closed", "merged"} {
		for _, again := range []bool{false, true} {
			name := state
			if again {
				name += "/hook changed again"
			}
			t.Run(name, func(t *testing.T) { repairCase(t, state, again) })
		}
	}
}

func repairCase(t *testing.T, state string, again bool) {
	f, _ := firstRelease(t)
	addPack(t, f, "v0.4.0-155", hookA, nil)
	pr := staleUpdate(t, f, "v0.4.0-160", packRelease(nil, hookB), hookPath)
	if got := messages(t, f, "main")[:2]; !slices.Equal(got, []string{
		"Record the release tree of release v0.4.0-155 with the packs of main",
		"Merge pull request #1: Add Posit Connect VM"}) {
		t.Fatalf("main has the commits %q", got)
	}
	if got := messages(t, f, UpstreamBranch)[:2]; !slices.Equal(got, []string{
		"Release v0.4.0-160", "Release v0.4.0-155"}) {
		t.Fatalf("upstream has the commits %q", got)
	}
	if read(t, f, "main", hookPath) != hookA || read(t, f, pr.Branch, hookPath) != hookA ||
		read(t, f, UpstreamBranch, hookPath) != hookB {
		t.Fatal("the forge is not in the live state")
	}
	switch state {
	case "closed":
		if err := f.ClosePull(pr.ID); err != nil {
			t.Fatal(err)
		}
	case "merged":
		if _, err := f.MergePull(pr.ID, pr.HeadCommit, "orchestrator",
			"2026-12-02T14:00:00.000Z"); err != nil {
			t.Fatal(err)
		}
	}
	hook := hookB
	if again {
		hook = hookC
	}
	p, found := prepareWith(t, f, "v0.4.0-170",
		packRelease(map[string]string{"README.md": "Platform 2\n"}, hook))
	if !found || len(p.Conflicts) != 0 || !slices.Contains(p.Paths, hookPath) {
		t.Fatalf("the next update proposed %+v, %t; want the hook with no conflict", p, found)
	}
	wantHook(t, f, p.Branch, hook)
}

// The pull request of release X is still open when a pack is added. The record of the
// release tree keeps the files of main, which do not have the changes of X yet. The next
// start with X opens a new pull request that brings them. The hook, whose content main has
// already, keeps the mode of main.
func TestAStartAfterAnAdditionBringsTheReleaseWhoseUpdateIsStillOpen(t *testing.T) {
	f, _ := firstRelease(t)
	changes := map[string]string{"README.md": "Platform X\n"}
	first, found := prepareWith(t, f, "X", packRelease(changes, ""))
	if !found {
		t.Fatal("release X proposed nothing")
	}
	openPull(t, f, first)
	addPack(t, f, "X", hookA, changes)
	if read(t, f, "main", readme) != "Platform\n" {
		t.Fatal("the addition brought the change of release X to main")
	}
	p, found := prepareWith(t, f, "X", packRelease(changes, hookA))
	if !found || p.Branch == first.Branch || len(p.Conflicts) != 0 ||
		!slices.Equal(p.Paths, []string{readme}) {
		t.Fatalf("the start after the addition proposed %+v, %t; want a new pull request "+
			"with the readme only", p, found)
	}
	if read(t, f, p.Branch, readme) != "Platform X\n" {
		t.Fatal("the new pull request does not bring the change of release X")
	}
}

// A pack removed after its addition leaves no file behind and no conflict. Added again under
// a later release, its files take the changes of the release after that.
func TestAPackRemovedAndAddedAgainMergesTheNextReleases(t *testing.T) {
	f, _ := firstRelease(t)
	addPack(t, f, "A", hookA, nil)
	if _, err := f.Commit(CommitRequest{Repo: repo, Branch: "pack-remove/connect-vm",
		Base: "main", Author: "clanker-packs", Message: "Remove Posit Connect VM",
		Deletes: []string{hookPath, confPath}}); err != nil {
		t.Fatal(err)
	}
	mergePull(t, f, "pack-remove/connect-vm", "Remove Posit Connect VM")
	if err := f.RecordRelease(repo, packRelease(nil, ""), "A"); err != nil {
		t.Fatal(err)
	}
	readmeB := map[string]string{"README.md": "B\n"}
	p, found := prepareWith(t, f, "B", packRelease(readmeB, ""))
	if !found || len(p.Conflicts) != 0 || !slices.Equal(p.Paths, []string{readme}) {
		t.Fatalf("release B proposed %+v, %t; want the readme only", p, found)
	}
	if _, err := f.ReadFile(repo, p.Branch, hookPath); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("the branch of release B has the hook of the removed pack: %v", err)
	}
	if _, err := f.MergePull(openPull(t, f, p).ID, p.Head, "orchestrator",
		"2026-12-02T13:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	addPack(t, f, "B", hookB, readmeB)
	next, found := prepareWith(t, f, "C", packRelease(readmeB, hookC))
	if !found || len(next.Conflicts) != 0 || !slices.Equal(next.Paths, []string{hookPath}) {
		t.Fatalf("release C proposed %+v, %t; want the hook only, with no conflict", next,
			found)
	}
	wantHook(t, f, next.Branch, hookC)
}
