package orchestrator

import (
	"fmt"
	"io/fs"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
)

// A release brings its runbooks, policies and notification routes into the runbooks
// repository as it brings its platform code into the platform repository (release.go): the
// branch upstream holds the release tree of the last import, as the seed builds it, and the
// branch platform-update/<release>-<commit> merges a new release with main by the
// three-way merge, so that the changes on main stay. The release tree has the runbooks of
// each installed pack in jobs/<pack>/, at the version of the release. The pull request goes
// through the pipeline as a work item of kind runbooks-update (runbookschange.go): a person
// approves it, also when it changes only one runbook.

// KindRunbooksUpdate is the kind of the work item of a pull request that brings the
// runbooks, the policies and the notification routes of a new release into the runbooks
// repository.
const KindRunbooksUpdate = "runbooks-update"

// StartRunbooksUpstream gives the runbooks repository the branch upstream at the head of main
// when it has none, as a repository from before the updates of the runbooks has. Until then
// only the core wrote to that main: the seed, the move of the runbooks to the directories of
// the packs, and the runbooks of the packs that were added or removed. So the head of main is
// the release tree of the releases before, and the next release merges into it as a change
// of the release only. Call it at the start, after MigrateRunbooks and before a person can
// push.
func (o *Orchestrator) StartRunbooksUpstream() error {
	started, err := o.Forge.StartUpstream(RunbooksRepo)
	if err != nil || !started {
		return err
	}
	head, err := o.Forge.Head(RunbooksRepo, forge.UpstreamBranch)
	if err != nil {
		return err
	}
	o.emit(audit.Event{Type: "runbooks.upstream_started", Actor: "orchestrator",
		Summary: fmt.Sprintf("The branch %s of %s starts at the head of main, %s",
			forge.UpstreamBranch, RunbooksRepo, shortCommit(head)),
		Data: map[string]any{"commit": head}})
	return nil
}

// ProposeRunbooksRelease brings the runbooks, the policies and the notification routes of a
// release into the runbooks repository. When they differ from those of the release that the
// core imported last, the core opens a pull request that merges the release with main, and
// its work item in environment env, the one environment of the core. It returns false when
// the release brings nothing new, also when its pull request was opened before.
func (o *Orchestrator) ProposeRunbooksRelease(env, release string, sources map[string]fs.FS) (
	PlatformUpdate, bool, error) {
	if _, ok := o.Envs[env]; !ok {
		return PlatformUpdate{}, false, fmt.Errorf("environment %q is not configured", env)
	}
	p, found, err := o.Forge.PrepareRelease(RunbooksRepo, sources, release)
	if err != nil || !found {
		return PlatformUpdate{}, false, err
	}
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: RunbooksRepo, Branch: p.Branch,
		Title: runbooksReleaseTitle(p), Body: runbooksReleaseBody(p),
		Author: forge.ReleaseAuthor}, o.now())
	if err != nil {
		return PlatformUpdate{}, false, err
	}
	o.emit(audit.Event{Type: "runbooks.update_proposed", Actor: forge.ReleaseAuthor, Env: env,
		Summary: fmt.Sprintf("Pull request #%d: %s", pr.ID, pr.Title),
		Data: map[string]any{"release": p.Release, "pr": pr.ID, "branch": pr.Branch,
			"commit": pr.HeadCommit, "paths": p.Paths, "conflicts": p.Conflicts}})
	update, err := o.routeRunbooksRelease(env, pr)
	update.Conflicts = p.Conflicts
	return update, true, err
}

// routeRunbooksRelease puts the pull request of a release of the runbooks repository through
// the pipeline: a work item of kind runbooks-update, which checks the files and waits for
// approval. The pull request names the work item before the attach, so that the next start
// does not make another one.
func (o *Orchestrator) routeRunbooksRelease(env string, pr forge.PullRequest) (PlatformUpdate,
	error) {
	update := PlatformUpdate{Pull: pr}
	wi, err := o.Create(NewWorkItem{Title: pr.Title, Kind: KindRunbooksUpdate, Env: env,
		Trigger: pr.Body, Actor: forge.ReleaseAuthor})
	if err != nil {
		return update, err
	}
	update.WorkItem = wi
	if err := o.Forge.SetPullWorkItem(pr.ID, wi.ID); err != nil {
		return update, err
	}
	update.WorkItem, err = o.AttachPull(wi.ID, pr.ID, forge.ReleaseAuthor)
	return update, err
}

// runbooksReleaseTitle is the title of the pull request of a release of the runbooks
// repository, with the number of conflicts.
func runbooksReleaseTitle(p forge.Proposal) string {
	title := "Update the runbooks and the policies to release " + p.Release
	switch len(p.Conflicts) {
	case 0:
		return title
	case 1:
		return title + " (1 file conflicts)"
	default:
		return fmt.Sprintf("%s (%d files conflict)", title, len(p.Conflicts))
	}
}

// runbooksReleaseBody is the description of the pull request of a release of the runbooks
// repository, and the trigger of its work item.
func runbooksReleaseBody(p forge.Proposal) string {
	parts := []string{fmt.Sprintf("The core started with release %s. Its runbooks, policies "+
		"and notification routes differ from the release on the branch %s, which the core "+
		"imported last. This pull request merges release %s with main of %s, so the changes "+
		"on main stay. The runbooks of each installed pack are in %s/<pack>/, at the version "+
		"of the release.", p.Release, forge.UpstreamBranch, p.Release, RunbooksRepo,
		RunbookJobsDir)}
	if len(p.Conflicts) > 0 {
		parts = append(parts, fmt.Sprintf("Conflicts: main and the release both changed %s. "+
			"This pull request keeps the version of main of each file. Compare each file with "+
			"the branch %s, and bring the changes in a new pull request.",
			strings.Join(p.Conflicts, ", "), forge.UpstreamBranch))
	}
	parts = append(parts, "The tier rules at main decide the tier of this change, and a "+
		"person approves it. The merge changes no layer: the core reads the policy and the "+
		"runbooks at the head of main.")
	return strings.Join(parts, "\n\n")
}
