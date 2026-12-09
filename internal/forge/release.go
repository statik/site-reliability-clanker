package forge

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// UpstreamBranch holds the release tree of the release that the core imported last: the
// files that the core builds from its bundled source files, with no change made in the
// forge. It is the base of the three-way merge of the next release, so that the merge
// keeps the changes that were made on main.
const UpstreamBranch = "upstream"

// ReleaseBranchPrefix starts the name of the branch of each pull request that brings a
// release.
const ReleaseBranchPrefix = "platform-update/"

// ReleaseAuthor is the author of the commits and the pull requests of an imported release.
const ReleaseAuthor = "clanker-release"

// SeedRelease creates the repository from the sources, as Seed does, with the branch
// upstream at its first commit. It does nothing when the repository exists: PrepareRelease
// gives the branch upstream to a repository that was seeded before the branch existed.
func (f *Forge) SeedRelease(repo string, sources map[string]fs.FS, message string) error {
	if f.Exists(repo) {
		return nil
	}
	if err := f.Seed(repo, sources, message); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.storageLocked(repo)
	if err != nil {
		return err
	}
	repository, err := open(s)
	if err != nil {
		return err
	}
	_, err = upstreamHead(s, repository)
	return err
}

// StartUpstream gives the branch upstream to a repository that has none, at the head of
// main, and reports whether it did. The core calls it for a repository in which only the
// core wrote to main until then: main holds the release tree of the releases before, as the
// core built it, so the next release merges into it as a change of the release only.
func (f *Forge) StartUpstream(repo string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.storageLocked(repo)
	if err != nil {
		return false, err
	}
	_, err = s.Reference(branchRef(UpstreamBranch))
	if err == nil || !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return false, err
	}
	main, err := s.Reference(branchRef(mainBranch))
	if err != nil {
		return false, fmt.Errorf("find main of %s: %w", repo, err)
	}
	return true, moveBranch(s, UpstreamBranch, main.Hash(), plumbing.ZeroHash)
}

// upstreamHead returns the head of the branch upstream. A repository that was seeded before
// the branch existed gets it at the first commit of main, which holds the release tree of
// its first release.
func upstreamHead(s *sqlStorage, repository *git.Repository) (*object.Commit, error) {
	_, err := s.Reference(branchRef(UpstreamBranch))
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		first, err := firstCommit(repository, s.repo)
		if err != nil {
			return nil, err
		}
		if err := moveBranch(s, UpstreamBranch, first, plumbing.ZeroHash); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return commitAt(repository, s.repo, UpstreamBranch)
}

// firstCommit returns the first commit of main: the end of the chain of its first parents.
func firstCommit(repository *git.Repository, repo string) (plumbing.Hash, error) {
	commit, err := commitAt(repository, repo, mainBranch)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	for commit.NumParents() > 0 {
		if commit, err = commit.Parent(0); err != nil {
			return plumbing.ZeroHash, fmt.Errorf("read the history of main in %s: %w", repo,
				err)
		}
	}
	return commit.Hash, nil
}

// Proposal is a release whose files differ from those of the release before it, merged
// with main on a new branch. The caller opens the pull request of the branch.
type Proposal struct {
	Release string
	Branch  string
	// Main is the commit of main that the merge starts from. Head, the commit of Branch, has
	// Main as its first parent and the commit of the release on the branch upstream as its
	// second parent.
	Main, Head string
	// Conflicts are the files that main and the release both changed in ways that do not
	// combine. Head keeps the version of main of each.
	Conflicts []string
	// Paths are the files that Head changes against Main.
	Paths []string
}

// PrepareRelease brings the files of a release into the repository and merges them with
// main. Each of its two steps can run again after a stop:
//
//  1. When the files of the sources differ from the files on the branch upstream, it
//     commits them there, on top of the commit of the release before. A repository with
//     no branch upstream gets it first, at the first commit of main.
//  2. When the head of upstream came from a release (it is not the first commit of the
//     repository) and no pull request exists for it, it merges that commit with main on a
//     new branch, and returns the proposal with true. A merge that changes no file of
//     main proposes nothing: main has the release already, for example after the addition
//     of a pack that RecordRelease committed on upstream too.
//
// A start with the files of the last release returns false, also when the pull request of
// that release was closed. A start that stopped after step 1 proposes the release at the
// next start. A start that runs at the same time as another one fails in step 1 when the
// other one moved upstream first.
func (f *Forge) PrepareRelease(repo string, sources map[string]fs.FS, release string) (
	Proposal, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.storageLocked(repo)
	if err != nil {
		return Proposal{}, false, err
	}
	repository, err := open(s)
	if err != nil {
		return Proposal{}, false, err
	}
	imported, err := f.importRelease(s, repository, sources, release)
	if err != nil {
		return Proposal{}, false, err
	}
	if imported.NumParents() == 0 {
		return Proposal{}, false, nil
	}
	proposed, err := f.proposed(repo, imported.Hash)
	if err != nil || proposed {
		return Proposal{}, false, err
	}
	p := Proposal{Release: release,
		Branch: ReleaseBranchPrefix + refName(release) + "-" + shortHash(imported.Hash)}
	return f.mergeRelease(s, repository, imported, p)
}

// importRelease commits the files of the sources on the branch upstream when they differ
// from the files there, and returns the head of upstream.
func (f *Forge) importRelease(s *sqlStorage, repository *git.Repository,
	sources map[string]fs.FS, release string) (*object.Commit, error) {
	upstream, err := upstreamHead(s, repository)
	if err != nil {
		return nil, err
	}
	files, err := readSources(s, sources)
	if err != nil {
		return nil, err
	}
	tree, err := s.writeTree(files)
	if err != nil {
		return nil, err
	}
	if tree == upstream.TreeHash {
		return upstream, nil
	}
	hash, err := f.writeCommit(s, files, ReleaseAuthor, "Release "+release, upstream.Hash)
	if err != nil {
		return nil, err
	}
	if err := moveBranch(s, UpstreamBranch, hash, upstream.Hash); err != nil {
		return nil, err
	}
	commit, err := repository.CommitObject(hash)
	if err != nil {
		return nil, fmt.Errorf("read the commit of release %s in %s: %w", release, s.repo, err)
	}
	return commit, nil
}

// RecordRelease commits the files of the sources on the branch upstream when they differ
// from the files there, and makes that commit a parent of main with a commit that keeps the
// files of main. It proposes nothing. The core calls it when the packs of the environment
// change, so that upstream has the release tree of the release that runs for the packs of
// main, main has it in its history, and the next release merges into the files of the packs
// from it without a conflict.
func (f *Forge) RecordRelease(repo string, sources map[string]fs.FS, release string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.storageLocked(repo)
	if err != nil {
		return err
	}
	repository, err := open(s)
	if err != nil {
		return err
	}
	imported, err := f.importRelease(s, repository, sources, release)
	if err != nil {
		return err
	}
	main, err := commitAt(repository, repo, mainBranch)
	if err != nil {
		return err
	}
	if known, err := imported.IsAncestor(main); err != nil || known {
		return err
	}
	files, err := filesAt(main)
	if err != nil {
		return err
	}
	head, err := f.writeCommit(s, files, ReleaseAuthor, "Record the release tree of release "+
		release+" with the packs of main", main.Hash, imported.Hash)
	if err != nil {
		return err
	}
	return moveBranch(s, mainBranch, head, main.Hash)
}

// proposed reports whether a pull request exists, in any state, for the branch of the
// commit of a release.
func (f *Forge) proposed(repo string, release plumbing.Hash) (bool, error) {
	pulls, err := f.Pulls(repo)
	if err != nil {
		return false, err
	}
	suffix := "-" + shortHash(release)
	for _, p := range pulls {
		if strings.HasPrefix(p.Branch, ReleaseBranchPrefix) && strings.HasSuffix(p.Branch,
			suffix) {
			return true, nil
		}
	}
	return false, nil
}

// mergeRelease merges the commit of the release into main on the branch of p, and returns
// p with the merge.
func (f *Forge) mergeRelease(s *sqlStorage, repository *git.Repository,
	imported *object.Commit, p Proposal) (Proposal, bool, error) {
	main, err := commitAt(repository, s.repo, mainBranch)
	if err != nil {
		return Proposal{}, false, err
	}
	merged, conflicts, err := mergeReleaseTrees(s, main, imported)
	if err != nil {
		return Proposal{}, false, fmt.Errorf("merge release %s with main of %s: %w",
			p.Release, s.repo, err)
	}
	before, err := filesAt(main)
	if err != nil {
		return Proposal{}, false, err
	}
	if len(changedFiles(before, merged)) == 0 && len(conflicts) == 0 {
		return Proposal{}, false, nil
	}
	head, err := f.writeCommit(s, merged, ReleaseAuthor, "Merge release "+p.Release+
		" into main", main.Hash, imported.Hash)
	if err != nil {
		return Proposal{}, false, err
	}
	// No pull request uses the branch yet. A start that stopped before it opened one left
	// the branch, and this merge, with the newest main, replaces it.
	if err := s.SetReference(plumbing.NewHashReference(branchRef(p.Branch), head)); err != nil {
		return Proposal{}, false, err
	}
	p.Main, p.Head = main.Hash.String(), head.String()
	p.Conflicts, p.Paths = conflicts, changedFiles(before, merged)
	return p, true, nil
}

// mergeReleaseTrees merges the commit of a release into main as mergeTrees does, with one
// difference: a file of main whose content is a copy that a release on upstream gave the
// same path is not a change of main (releaseCopies). The release's version replaces it, also
// when the common commit has other content.
func mergeReleaseTrees(s *sqlStorage, main, imported *object.Commit) (map[string]file,
	[]string, error) {
	sides, err := threeWay(main, imported)
	if err != nil {
		return nil, nil, err
	}
	if err := releaseCopies(imported, sides); err != nil {
		return nil, nil, err
	}
	return mergeFiles(sides.base, sides.ours, sides.theirs, s.mergeFile)
}

// releaseCopies finds each file of main whose content differs from the common commit but is
// the content of the same path in a release on upstream, from imported back to the first
// commit, and makes the version of main the base of that file. No person edited such a
// file: main holds an older release's copy, for example because a merge of a release kept
// the copy of main of a file that conflicted, or because RecordRelease kept the files of
// main while the update of that release was open. A file whose content equals the common
// commit is left to the merge, which keeps the mode of main when only main changed it. The
// cost is that a file that a person or a work item sets back to the exact copy of an older
// release gets the newer release's copy in the next update.
func releaseCopies(imported *object.Commit, sides mergeSides) error {
	pending := map[string]plumbing.Hash{}
	for path, ours := range sides.ours {
		if base, ok := sides.base[path]; ok && ours.Hash != base.Hash {
			pending[path] = ours.Hash
		}
	}
	for commit := imported; len(pending) > 0; {
		if err := matchRelease(commit, sides, pending); err != nil {
			return err
		}
		if commit.NumParents() == 0 {
			return nil
		}
		parent, err := commit.Parent(0)
		if err != nil {
			return fmt.Errorf("read the history of %s: %w", UpstreamBranch, err)
		}
		commit = parent
	}
	return nil
}

// matchRelease makes the version of main the base of each pending file whose content the
// release commit has at the same path, and takes that file out of pending. The release has
// no copy of a path that it does not have, also when a directory of the path was a file in
// that release: the storage then finds no tree object.
func matchRelease(commit *object.Commit, sides mergeSides, pending map[string]plumbing.Hash) error {
	tree, err := commit.Tree()
	if err != nil {
		return fmt.Errorf("read the tree of release commit %s: %w", commit.Hash, err)
	}
	for path, hash := range pending {
		entry, err := tree.FindEntry(path)
		switch {
		case errors.Is(err, object.ErrEntryNotFound), errors.Is(err, object.ErrDirectoryNotFound),
			errors.Is(err, plumbing.ErrObjectNotFound):
		case err != nil:
			return fmt.Errorf("find %s in release commit %s: %w", path, commit.Hash, err)
		case entry.Hash == hash:
			sides.base[path] = sides.ours[path]
			delete(pending, path)
		}
	}
	return nil
}

// changedFiles lists the paths whose file differs between two sets of files, sorted.
func changedFiles(before, after map[string]file) []string {
	paths := []string{}
	for path, entry := range before {
		if other, ok := after[path]; !ok || other != entry {
			paths = append(paths, path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths
}

// shortHash is the start of a commit hash that names the branch of its release.
func shortHash(hash plumbing.Hash) string { return hash.String()[:12] }

// refName makes a release name safe as a part of a branch name: ASCII letters, digits,
// '.', '_' and '-', with no two dots in a row and no dot or dash at an end.
func refName(release string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			return r
		default:
			return '-'
		}
	}, release)
	for strings.Contains(name, "..") {
		name = strings.ReplaceAll(name, "..", ".")
	}
	name = strings.Trim(name, ".-")
	if name == "" {
		return "release"
	}
	return name
}
