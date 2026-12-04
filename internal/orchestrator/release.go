package orchestrator

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
)

// KindPlatformUpdate is the kind of the work item of a pull request that brings the
// platform code of a new release of the core into the forge.
const KindPlatformUpdate = "platform-update"

// PlatformUpdate is what the core did with a pull request of a release.
type PlatformUpdate struct {
	Pull forge.PullRequest
	// WorkItem plans the layers that the pull request changes and that have state. Its ID
	// is empty when the pull request merged without a plan.
	WorkItem WorkItem
	// Merged is true when the pull request merged without a plan, because no layer that it
	// changes has state.
	Merged bool
	// Conflicts are the files that main and the release both changed in ways that do not
	// combine. The pull request keeps the version of main of each.
	Conflicts []string
}

// releaseScope is what the pull request of a release changes in an environment.
type releaseScope struct {
	// planned are the layers that the work item plans: those that have state.
	planned []string
	// unplanned are the layers that have no state. The next blank-slate deployment applies
	// them from main.
	unplanned []string
	// bootstrap is true when the pull request changes layer 00-bootstrap on a cloud. The
	// installer applies that layer from the same release before the core starts.
	bootstrap bool
	// inputs are the installed packs whose inputs changed since the last apply of
	// 40-platform, when the pull request changes the application layer. The work item plans
	// 40-platform for them (withNewInputs).
	inputs []pack.Pack
}

// releaseScope sorts the touched layers of the environment. A layer that was never
// applied is not planned: a plan of it would create the layer, which is the work of a
// blank-slate deployment and its approval.
func (o *Orchestrator) releaseScope(env string, touched map[string]bool) (releaseScope,
	error) {
	touched, inputs, err := o.withNewInputs(env, touched)
	if err != nil {
		return releaseScope{}, err
	}
	scope := releaseScope{planned: []string{}, unplanned: []string{}, inputs: inputs}
	for _, layer := range applyOrder(touched) {
		if layer == Layers[0] && o.Envs[env].OnCloud() {
			scope.bootstrap = true
			continue
		}
		state, err := o.hasState(env, layer)
		if err != nil {
			return releaseScope{}, err
		}
		if state {
			scope.planned = append(scope.planned, layer)
		} else {
			scope.unplanned = append(scope.unplanned, layer)
		}
	}
	return scope, nil
}

// withNewInputs adds 40-platform to the layers of a release that changes the application
// layer while the inputs of an installed pack differ from the last apply of 40-platform,
// such as the generated password that a new version of a pack brings (docs/PACKS.md D.4).
// The new deploy files can read that value from the Secret <name>-inputs, and only
// 40-platform writes it, so its apply comes first. The work item of new inputs cannot run
// beside the update, which changes the same layers. It returns those packs.
func (o *Orchestrator) withNewInputs(env string, touched map[string]bool) (map[string]bool,
	[]pack.Pack, error) {
	if !touched[AppLayer] {
		return touched, nil, nil
	}
	changed, _, err := o.changedInputs(env)
	if err != nil || len(changed) == 0 {
		return touched, nil, err
	}
	touched = maps.Clone(touched)
	touched[pack.TargetsLayer] = true
	return touched, changed, nil
}

// hasState reports whether the layer of the environment has state: it has outputs, or an
// apply of it ran, also one that failed after it created a part of its resources.
func (o *Orchestrator) hasState(env, layer string) (bool, error) {
	if o.layerApplied(env, layer) {
		return true, nil
	}
	var applied bool
	err := o.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM jobs JOIN work_items
		ON work_items.id = jobs.work_item WHERE work_items.env = $1 AND jobs.layer = $2
		AND jobs.kind = 'apply')`, env, layer).Scan(&applied)
	if err != nil {
		return false, fmt.Errorf("find the applies of layer %s of %s: %w", layer, env, err)
	}
	return applied, nil
}

// scopeOf returns the scope in the environment of a change at commit to the paths.
func (o *Orchestrator) scopeOf(env, commit string, paths []string) (releaseScope, error) {
	touched, err := o.touchedLayers(o.Envs[env].Cloud, commit, paths)
	if err != nil {
		return releaseScope{}, err
	}
	return o.releaseScope(env, touched)
}

// ProposeRelease brings the platform code of a release into the forge. When it differs
// from the platform code of the release that the core imported last, the core opens a
// pull request that merges the release with main, so that the changes on main stay. The
// pull request goes through the pipeline of environment env, the one environment of the
// core. ProposeRelease returns false when the release brings nothing new, also when its
// pull request was opened before, by this start or an earlier one.
func (o *Orchestrator) ProposeRelease(env, release string, sources map[string]fs.FS) (
	PlatformUpdate, bool, error) {
	if _, ok := o.Envs[env]; !ok {
		return PlatformUpdate{}, false, fmt.Errorf("environment %q is not configured", env)
	}
	p, found, err := o.Forge.PrepareRelease(PlatformRepo, sources, release)
	if err != nil || !found {
		return PlatformUpdate{}, false, err
	}
	scope, err := o.scopeOf(env, p.Head, p.Paths)
	if err != nil {
		return PlatformUpdate{}, false, err
	}
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: PlatformRepo, Branch: p.Branch,
		Title: releaseTitle(p), Body: releaseBody(p, env, scope), Author: forge.ReleaseAuthor},
		o.now())
	if err != nil {
		return PlatformUpdate{}, false, err
	}
	o.emitProposal(env, p, pr, scope)
	update, err := o.routeRelease(env, pr)
	update.Conflicts = p.Conflicts
	return update, true, err
}

// emitProposal records the pull request of a release, and its conflicts, in the audit log.
func (o *Orchestrator) emitProposal(env string, p forge.Proposal, pr forge.PullRequest,
	scope releaseScope) {
	o.emit(audit.Event{Type: "platform.update_proposed", Actor: forge.ReleaseAuthor, Env: env,
		Summary: fmt.Sprintf("Pull request #%d: %s", pr.ID, pr.Title),
		Data: map[string]any{"release": p.Release, "pr": pr.ID, "branch": pr.Branch,
			"commit": pr.HeadCommit, "paths": p.Paths, "layers": scope.planned,
			"unplanned_layers": scope.unplanned, "bootstrap": scope.bootstrap,
			"new_inputs": scope.inputNames(), "conflicts": p.Conflicts}})
	if len(p.Conflicts) == 0 {
		return
	}
	o.emit(audit.Event{Type: "platform.update_conflicts", Actor: forge.ReleaseAuthor, Env: env,
		Summary: fmt.Sprintf("Release %s and main both changed %s. Pull request #%d keeps "+
			"the version of main", p.Release, strings.Join(p.Conflicts, ", "), pr.ID),
		Data: map[string]any{"release": p.Release, "pr": pr.ID, "conflicts": p.Conflicts}})
}

// FinishReleases puts each open pull request of a release that has no work item through
// the pipeline of environment env, in the platform repository and in the runbooks
// repository. A start that stopped after it opened the pull request leaves it so.
func (o *Orchestrator) FinishReleases(env string) ([]PlatformUpdate, error) {
	routes := map[string]func(string, forge.PullRequest) (PlatformUpdate, error){
		PlatformRepo: o.routeRelease, RunbooksRepo: o.routeRunbooksRelease}
	updates := []PlatformUpdate{}
	for _, repo := range []string{PlatformRepo, RunbooksRepo} {
		pulls, err := o.Forge.Pulls(repo)
		if err != nil {
			return updates, err
		}
		for _, pr := range pulls {
			if !unroutedRelease(pr) {
				continue
			}
			update, err := routes[repo](env, pr)
			if err != nil {
				return updates, err
			}
			updates = append(updates, update)
		}
	}
	return updates, nil
}

// unroutedRelease reports whether a pull request is an open pull request of a release that
// has no work item.
func unroutedRelease(pr forge.PullRequest) bool {
	return pr.State == "open" && pr.WorkItem == "" && pr.Author == forge.ReleaseAuthor &&
		strings.HasPrefix(pr.Branch, forge.ReleaseBranchPrefix)
}

// routeRelease puts the pull request of a release through the pipeline of the environment:
// a work item that plans the layers with state, or a merge without a plan when no layer
// that the pull request changes has state. The pull request names the work item before the
// attach, so that a failed attach leaves a failed work item that can run again, and the
// next start does not make another one.
func (o *Orchestrator) routeRelease(env string, pr forge.PullRequest) (PlatformUpdate, error) {
	update := PlatformUpdate{Pull: pr}
	paths, err := o.Forge.ChangedPaths(PlatformRepo, pr.BaseCommit, pr.HeadCommit)
	if err != nil {
		return update, err
	}
	scope, err := o.scopeOf(env, pr.HeadCommit, paths)
	if err != nil {
		return update, err
	}
	if len(scope.planned) == 0 {
		return o.mergeUnplanned(env, pr)
	}
	wi, err := o.Create(NewWorkItem{Title: pr.Title, Kind: KindPlatformUpdate, Env: env,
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

// mergeUnplanned merges the pull request of a release that changes no layer with state.
// Nothing that runs uses its code yet: the next blank-slate deployment applies it.
func (o *Orchestrator) mergeUnplanned(env string, pr forge.PullRequest) (PlatformUpdate,
	error) {
	merged, err := o.Forge.MergePull(pr.ID, pr.HeadCommit, forge.ReleaseAuthor, o.now())
	if err != nil {
		return PlatformUpdate{Pull: pr}, err
	}
	o.emit(audit.Event{Type: "pr.merged", Actor: forge.ReleaseAuthor, Env: env,
		Summary: fmt.Sprintf("Pull request #%d merged without a plan: no layer that it "+
			"changes has state in %s", pr.ID, env),
		Data: map[string]any{"pr": pr.ID, "merge_commit": merged, "commit": pr.HeadCommit,
			"planned": false}})
	pr.State = "merged"
	return PlatformUpdate{Pull: pr, Merged: true}, nil
}

// inputNames returns the names of the packs whose inputs changed.
func (scope releaseScope) inputNames() []string {
	names := []string{}
	for _, p := range scope.inputs {
		names = append(names, p.Name)
	}
	return names
}

// inputsNote says why the work item of a release plans 40-platform for new inputs of packs,
// or is empty.
func (scope releaseScope) inputsNote() string {
	if len(scope.inputs) == 0 || !slices.Contains(scope.planned, pack.TargetsLayer) {
		return ""
	}
	titles, secrets := []string{}, []string{}
	for _, p := range scope.inputs {
		titles, secrets = append(titles, p.Title), append(secrets, p.Name+"-inputs")
	}
	noun := "the Secret"
	if len(secrets) > 1 {
		noun = "the Secrets"
	}
	return fmt.Sprintf("The inputs of %s changed since the last apply of %s. The new deploy "+
		"files can read them from %s %s, which only that layer writes, so the work item plans "+
		"%s before %s.", strings.Join(titles, " and "), pack.TargetsLayer, noun,
		strings.Join(secrets, " and "), pack.TargetsLayer, AppLayer)
}

// releaseTitle is the title of the pull request of a release. It counts the conflicts, so
// that an approver sees them in each list.
func releaseTitle(p forge.Proposal) string {
	title := "Update the platform code to release " + p.Release
	switch len(p.Conflicts) {
	case 0:
		return title
	case 1:
		return title + " (1 file conflicts)"
	default:
		return fmt.Sprintf("%s (%d files conflict)", title, len(p.Conflicts))
	}
}

// releaseBody is the description of the pull request of a release. It is also the trigger
// of its work item, which the approval page shows.
func releaseBody(p forge.Proposal, env string, scope releaseScope) string {
	parts := []string{fmt.Sprintf("The core started with release %s. Its platform code "+
		"differs from the release on the branch %s, which the core imported last. This pull "+
		"request merges release %s with main, so the changes on main stay.", p.Release,
		forge.UpstreamBranch, p.Release)}
	if len(p.Conflicts) > 0 {
		parts = append(parts, fmt.Sprintf("Conflicts: main and the release both changed %s. "+
			"This pull request keeps the version of main of each file, so it does not bring "+
			"the release changes to them. Compare each file with the branch %s, and bring "+
			"the changes in a new pull request.", strings.Join(p.Conflicts, ", "),
			forge.UpstreamBranch))
	}
	if scope.bootstrap {
		parts = append(parts, "Layer 00-bootstrap is applied by the installer from the same "+
			"release before the core starts. The work item does not plan it.")
	}
	if note := scope.inputsNote(); note != "" {
		parts = append(parts, note)
	}
	if len(scope.planned) > 0 {
		parts = append(parts, fmt.Sprintf("The work item plans %s in environment %s.",
			strings.Join(scope.planned, ", "), env))
	} else {
		parts = append(parts, fmt.Sprintf("No layer that this pull request changes has "+
			"state in environment %s, so the core merges it without a plan.", env))
	}
	switch len(scope.unplanned) {
	case 0:
	case 1:
		parts = append(parts, fmt.Sprintf("Layer %s has no state in environment %s. The "+
			"next blank-slate deployment applies it from main.", scope.unplanned[0], env))
	default:
		parts = append(parts, fmt.Sprintf("Layers %s have no state in environment %s. The "+
			"next blank-slate deployment applies them from main.",
			strings.Join(scope.unplanned, ", "), env))
	}
	parts = append(parts, fmt.Sprintf("Every environment of this forge shares the platform "+
		"code. This core manages one environment, %s, so only %s is planned and applied.",
		env, env))
	return strings.Join(parts, "\n\n")
}
