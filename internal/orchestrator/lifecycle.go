package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// The addition and the removal of an application pack (docs/PACKS.md C.5). Each is a work
// item with a pull request on the platform repository, which goes through the pipeline as
// every change does. When its pull request merges, the core records the packs of the
// environment again.

// CatalogPack is a pack that the control plane can install, with where it comes from.
type CatalogPack struct {
	Pack pack.Pack
	// Origin is "built in", "directory" or the address of the repository of the pack.
	Origin string
	// SHA256 is the hash of the files of the pack.
	SHA256 string
}

// packAuthor is the author of the commits and the pull requests of an addition or a
// removal.
const packAuthor = "clanker-packs"

// errHostTarget means that a host pack cannot be added to an environment whose target
// makes no machine for it.
var errHostTarget = errors.New("the pack runs on a machine of its own, which only the " +
	"layers of the target " + applayer.HostCloud + " make")

// errNoDomain means that the target of the environment has no domain for host names.
var errNoDomain = errors.New("this environment has no domain for the host names of " +
	"applications, so it can have one pack")

// Packs returns the installed packs of an environment with their manifests and routes.
func (o *Orchestrator) Packs(env string) ([]applayer.Installed, error) {
	installed, err := o.InstalledPacks(env)
	if err != nil {
		return nil, err
	}
	return Placed(installed, o.Catalog)
}

// AddPack opens the work item that adds a pack of the catalog to an environment, with its
// pull request, and plans it in the background. Only an approver or an admin can add a
// pack. A pack that is installed, that does not fit beside the installed packs, or that
// needs a host name on a target with no domain, is refused with ErrInvalid.
func (o *Orchestrator) AddPack(ctx context.Context, env, name, actor string) (WorkItem, error) {
	return o.AddPackWith(ctx, env, name, actor, nil)
}

// AddPackWith is AddPack with inputs that a person gives to a host pack with its addition,
// such as a licence (docs/PACKS.md E.12): the core writes them into the parameters of the
// host first, so that the apply runs the step licence after the step install. Without inputs
// of a person it gives those of the settings of the core.
func (o *Orchestrator) AddPackWith(ctx context.Context, env, name, actor string,
	inputs map[string]string) (WorkItem, error) {
	user, err := o.packChanger(actor)
	if err != nil {
		return WorkItem{}, err
	}
	installed, err := o.Packs(env)
	if err != nil {
		return WorkItem{}, err
	}
	candidate, err := o.addable(env, installed, name)
	if err != nil {
		return WorkItem{}, err
	}
	if len(inputs) > 0 {
		_, err = o.saveHostInputs(ctx, env, candidate.Pack, inputs, user.Name)
	} else {
		err = o.giveHostSettings(ctx, env, candidate.Pack)
	}
	if err != nil {
		return WorkItem{}, err
	}
	after := append(slices.Clone(installed), candidate)
	files, err := o.layerFiles(env, after)
	if err != nil {
		return WorkItem{}, err
	}
	deploy, err := deployFiles(candidate.Pack)
	if err != nil {
		return WorkItem{}, err
	}
	for file, content := range deploy {
		files[file] = content
	}
	title := "Add " + candidate.Pack.Title
	wi, err := o.StartWork(NewWorkItem{Title: title, Kind: KindPackAdd, Env: env,
		Layers: []string{pack.TargetsLayer, AppLayer}, Packs: []string{name}, Actor: user.Name,
		RequestedVia: RequestedViaOf(ctx),
		Trigger: fmt.Sprintf("%s added %s %s, release %s, from the catalog", user.Display,
			candidate.Pack.Title, candidate.Pack.Version, candidate.Pack.Releases.First)})
	if err != nil {
		return WorkItem{}, err
	}
	body := fmt.Sprintf("Adds the application pack %s %s to %s: its deploy files below "+
		"apps/%s/, its module in the application layer and its namespace, database and "+
		"claim in 40-platform. The first release is %s. %s", candidate.Pack.Title,
		candidate.Pack.Version, env, name, candidate.Pack.Releases.First, routeText(candidate))
	return o.openPackPull(ctx, wi, files, nil, body)
}

// RemovePack opens the work item that removes a pack and its database from an environment,
// with its pull request, and plans it in the background. Only an approver or an admin can
// remove a pack. The last pack of an environment cannot go.
func (o *Orchestrator) RemovePack(ctx context.Context, env, name, actor string) (WorkItem,
	error) {
	user, err := o.packChanger(actor)
	if err != nil {
		return WorkItem{}, err
	}
	installed, err := o.Packs(env)
	if err != nil {
		return WorkItem{}, err
	}
	at := slices.IndexFunc(installed, func(i applayer.Installed) bool {
		return i.Pack.Name == name
	})
	switch {
	case at < 0:
		return WorkItem{}, fmt.Errorf("%w: environment %s has no pack %s", ErrInvalid, env, name)
	case len(installed) == 1:
		return WorkItem{}, fmt.Errorf("%w: %s is the last pack of %s; an environment has at "+
			"least one", ErrInvalid, installed[at].Pack.Title, env)
	}
	removed := installed[at].Pack
	after := slices.Delete(slices.Clone(installed), at, at+1)
	files, err := o.layerFiles(env, after)
	if err != nil {
		return WorkItem{}, err
	}
	deletes, err := o.removedFiles(removed)
	if err != nil {
		return WorkItem{}, err
	}
	wi, err := o.StartWork(NewWorkItem{Title: "Remove " + removed.Title + " and its database",
		Kind: KindPackRemove, Env: env, Layers: []string{AppLayer, pack.TargetsLayer},
		Packs: []string{name}, Actor: user.Name, RequestedVia: RequestedViaOf(ctx),
		Trigger: fmt.Sprintf("%s removed %s", user.Display, removed.Title)})
	if err != nil {
		return WorkItem{}, err
	}
	body := fmt.Sprintf("Removes the application pack %s from %s: its Helm releases first, "+
		"then its namespaces, its claim, and its database and database role, which the "+
		"removal drops. The data of the application is gone after the apply.%s",
		removed.Title, env, backupText(removed))
	return o.openPackPull(ctx, wi, files, deletes, body)
}

// packChanger returns the user who adds or removes a pack: an approver or an admin.
func (o *Orchestrator) packChanger(actor string) (User, error) {
	user, err := o.GetUser(actor)
	if err != nil {
		return User{}, fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	if user.Role != "approver" && user.Role != "admin" {
		return User{}, fmt.Errorf("%w: %s has role %s; only an approver or an admin adds or "+
			"removes an application", ErrForbidden, user.Name, user.Role)
	}
	return user, nil
}

// addable returns the route of a pack of the catalog that can be added to the installed
// packs of an environment, or why it cannot.
func (o *Orchestrator) addable(env string, installed []applayer.Installed, name string) (
	applayer.Installed, error) {
	entry, ok := o.Catalog[name]
	if !ok {
		return applayer.Installed{}, fmt.Errorf("%w: the catalog has no pack %s", ErrInvalid,
			name)
	}
	manifests := []pack.Pack{}
	for _, i := range installed {
		manifests = append(manifests, i.Pack)
	}
	if err := pack.Fits(manifests, entry.Pack); err != nil {
		return applayer.Installed{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := o.checkTarget(env, entry.Pack); err != nil {
		return applayer.Installed{}, err
	}
	if err := o.checkInputs(env, entry.Pack); err != nil {
		return applayer.Installed{}, err
	}
	domain, err := o.appDomain(env)
	if err != nil {
		return applayer.Installed{}, err
	}
	if domain == "" && len(installed) > 0 {
		return applayer.Installed{}, fmt.Errorf("%w: %v", ErrInvalid, errNoDomain)
	}
	return applayer.Next(installed, entry.Pack), nil
}

// checkInputs refuses a pack whose inputs the settings of the core do not give, unless
// another tool supplies its Secret <name>-inputs by the rules of drift of the environment.
func (o *Orchestrator) checkInputs(env string, p pack.Pack) error {
	if o.PackInputs == nil {
		return nil
	}
	owner, err := o.InputsOwner(env, p.Name)
	if err != nil || owner != "" {
		return err
	}
	if err := o.PackInputs(p); err != nil {
		return fmt.Errorf("%w: %v; set it and start the control plane again", ErrInvalid, err)
	}
	return nil
}

// checkTarget refuses a host pack in an environment whose target makes no machine for it.
func (o *Orchestrator) checkTarget(env string, p pack.Pack) error {
	if cloud := o.Envs[env].Cloud; p.IsHost() && cloud != applayer.HostCloud {
		return fmt.Errorf("%w: %v; %s is on the target %s", ErrInvalid, errHostTarget, env,
			cloud)
	}
	return nil
}

// AddCheck says whether a pack of the catalog can be added to an environment now, and why
// not. The dashboard shows the reason beside the pack.
func (o *Orchestrator) AddCheck(env, name string) (string, error) {
	installed, err := o.Packs(env)
	if err != nil {
		return "", err
	}
	if _, err := o.addable(env, installed, name); err != nil {
		if errors.Is(err, ErrInvalid) {
			return strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "), nil
		}
		return "", err
	}
	return "", nil
}

// appDomain returns the domain of the host names of the applications of an environment:
// the output app_domain of 40-platform. An environment whose layer of the platform is not
// applied has none yet.
func (o *Orchestrator) appDomain(env string) (string, error) {
	outputs, err := store.LayerOutputs(o.DB, env, pack.TargetsLayer)
	if err != nil {
		return "", err
	}
	if len(outputs) == 0 {
		return "", fmt.Errorf("%w: the layer %s of %s is not applied yet; deploy the "+
			"environment first", ErrInvalid, pack.TargetsLayer, env)
	}
	domain, _ := outputs["app_domain"].(string)
	return domain, nil
}

// routeText says where a person finds the new pack.
func routeText(p applayer.Installed) string {
	if p.Hostname || p.Pack.Deploy.Route.Hostname {
		return fmt.Sprintf("It has the host name %s.<domain of the environment>; the "+
			"Overview shows its address after the apply.", p.Pack.Name)
	}
	return "It has the address of the gateway, which no other pack has."
}

// backupText names the backup runbook of a pack, when it has one.
func backupText(p pack.Pack) string {
	for _, part := range p.CheckParts() {
		if part.Name == "runbooks" && strings.Contains(part.Detail, "db-backup") {
			return " Run its runbook db-backup first to keep a copy of the data."
		}
	}
	return ""
}

// deployFiles returns the deploy files of a pack by their path in the platform repository,
// and its runbooks below apps/<name>/runbooks/: the approval of the addition covers them,
// and the core commits them to the runbooks repository when the addition merges.
func deployFiles(p pack.Pack) (map[string]string, error) {
	trees, err := p.PlatformFiles()
	if err != nil {
		return nil, fmt.Errorf("open the deploy files of the pack %s: %w", p.Name, err)
	}
	runbooks, err := p.RunbookFiles()
	if err != nil {
		return nil, fmt.Errorf("open the runbooks of the pack %s: %w", p.Name, err)
	}
	if runbooks != nil {
		trees[packRunbooksDir(p.Name)] = runbooks
	}
	files := map[string]string{}
	for dir, tree := range trees {
		err := fs.WalkDir(tree, ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := fs.ReadFile(tree, name)
			files[path.Join(dir, name)] = string(data)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("read the deploy files of the pack %s: %w", p.Name, err)
		}
	}
	return files, nil
}

// layerFiles returns the files of the layers on main of the platform repository for the
// packs of an environment after an addition or a removal: for each target, the generated
// file of each pack and moved.tf as the core writes them, and the tfvars files of main
// with the lines of the packs. A line of a pack that stays keeps its value on main, for
// example a version that an upgrade set.
func (o *Orchestrator) layerFiles(env string, packs []applayer.Installed) (map[string]string,
	error) {
	generated, err := applayer.Files(packs, o.PlatformSource)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for name, data := range generated {
		if path.Base(name) == applayer.VarsFile {
			continue
		}
		files["platform/"+name] = string(data)
	}
	for _, cloud := range pack.Clouds {
		if err := o.varsFiles(files, cloud, packs); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// varsFiles adds the tfvars files of the layers of one target to files, from main.
func (o *Orchestrator) varsFiles(files map[string]string, cloud string,
	packs []applayer.Installed) error {
	packs = applayer.ForCloud(cloud, packs)
	if len(packs) == 0 {
		return nil
	}
	stacks := "platform/stacks/" + cloud + "/"
	layerVars := stacks + AppLayer + "/" + applayer.VarsFile
	text, err := o.Forge.ReadFile(PlatformRepo, "main", layerVars)
	if errors.Is(err, forge.ErrFileNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", layerVars, err)
	}
	if files[layerVars], err = packLines(text, packs); err != nil {
		return err
	}
	platformVars := stacks + applayer.PlatformLayer + "/" + applayer.VarsFile
	if text, err = o.Forge.ReadFile(PlatformRepo, "main", platformVars); err != nil {
		return fmt.Errorf("read %s: %w", platformVars, err)
	}
	data, err := applayer.PlatformVars(packs, []byte(text))
	files[platformVars] = string(data)
	return err
}

// packLines returns the tfvars file of the application layer with the lines of the packs:
// the lines of a pack that stays as they are, the lines of a new pack added after them, and
// no line of a pack that goes. A line of the core stays.
func packLines(text string, packs []applayer.Installed) (string, error) {
	owned := map[string]bool{}
	for _, p := range packs {
		for _, name := range packVariables(p.Pack) {
			owned[name] = true
		}
	}
	lines, present := []string{}, map[string]bool{}
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		match := tfvarsLine.FindStringSubmatch(strings.TrimSpace(line))
		if match != nil && !owned[match[1]] && !slices.Contains(pack.CoreVariables(), match[1]) {
			continue
		}
		if match != nil {
			present[match[1]] = true
		}
		lines = append(lines, line)
	}
	for _, p := range packs {
		if present[p.Pack.VersionVariable] {
			continue
		}
		added, err := applayer.PackVars(p.Pack)
		if err != nil {
			return "", err
		}
		lines = append(lines, added...)
	}
	return applayer.Align(strings.Join(lines, "\n") + "\n"), nil
}

// packVariables returns the variables of a pack in the application layer.
func packVariables(p pack.Pack) []string {
	names := []string{p.VersionVariable}
	for _, s := range p.Deploy.Settings {
		names = append(names, s.Variable)
	}
	return names
}

// removedFiles returns the files of main of the platform repository that the removal of a
// pack deletes: its deploy files and its generated file in the stack of each target.
func (o *Orchestrator) removedFiles(p pack.Pack) ([]string, error) {
	deletes := []string{}
	files, err := o.Forge.Files(PlatformRepo, "main", p.PlatformDir())
	if err != nil {
		return nil, err
	}
	err = fs.WalkDir(files, p.PlatformDir(), func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			deletes = append(deletes, name)
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list the deploy files of the pack %s on main: %w", p.Name, err)
	}
	for _, cloud := range pack.Clouds {
		generated := path.Join("platform/stacks", cloud, AppLayer, applayer.AppFile(p.Name))
		_, err := o.Forge.ReadFile(PlatformRepo, "main", generated)
		if err == nil {
			deletes = append(deletes, generated)
		} else if !errors.Is(err, forge.ErrFileNotFound) {
			return nil, fmt.Errorf("read %s: %w", generated, err)
		}
	}
	return deletes, nil
}

// openPackPull commits the files of an addition or a removal on a new branch, opens its
// pull request, attaches it to the work item and plans the work item in the background.
func (o *Orchestrator) openPackPull(ctx context.Context, wi WorkItem, files map[string]string,
	deletes []string, body string) (WorkItem, error) {
	branch := fmt.Sprintf("%s/%s-%s", wi.Kind, wi.Packs[0], strings.ToLower(wi.ID))
	return o.openPull(ctx, wi, change{branch: branch, author: packAuthor, files: files,
		deletes: deletes, body: body})
}

// change is the commit and the pull request of a work item that the core writes.
type change struct {
	branch, author, body string
	files                map[string]string
	deletes              []string
}

// openPull commits the files of a change on a new branch, opens its pull request, attaches
// it to the work item and plans the work item in the background.
func (o *Orchestrator) openPull(ctx context.Context, wi WorkItem, c change) (WorkItem, error) {
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: c.branch,
		Base: "main", Author: c.author, Message: wi.Title, Files: c.files,
		Deletes: c.deletes}); err != nil {
		return wi, o.fail(&wi, "forge", fmt.Errorf("commit the change of %s: %w", wi.ID, err))
	}
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: PlatformRepo, Branch: c.branch,
		Title: wi.Title, Body: c.body, Author: c.author}, o.now())
	if err != nil {
		return wi, o.fail(&wi, "forge", fmt.Errorf("open the pull request of %s: %w", wi.ID,
			err))
	}
	if wi, err = o.AttachPull(wi.ID, pr.ID, c.author); err != nil {
		return wi, err
	}
	o.applies.Add(1)
	go func() {
		defer o.applies.Done()
		if _, err := o.PlanWorkItem(context.WithoutCancel(ctx), wi.ID); err != nil {
			o.emit(audit.Event{Type: "plan.failed", Actor: "orchestrator", Env: wi.Env,
				WorkItem: wi.ID, Summary: "Plan of " + wi.Title + " failed: " + err.Error()})
		}
	}()
	return wi, nil
}

// packsMerged records the packs of the environment after the pull request of an addition or
// a removal merged, and tells the core.
func (o *Orchestrator) packsMerged(ctx context.Context, wi WorkItem) error {
	if (wi.Kind != KindPackAdd && wi.Kind != KindPackRemove) || len(wi.Packs) != 1 {
		return nil
	}
	name := wi.Packs[0]
	switch wi.Kind {
	case KindPackAdd:
		entry := o.Catalog[name]
		installed, err := o.Packs(wi.Env)
		if err != nil {
			return err
		}
		placed := applayer.Next(installed, entry.Pack)
		if err := o.AddInstalledPack(InstalledPack{Env: wi.Env, Name: name,
			Version: entry.Pack.Version, SHA256: entry.SHA256, Origin: entry.Origin,
			Hostname: placed.Hostname, WorkItem: wi.ID}); err != nil {
			return err
		}
	case KindPackRemove:
		if err := o.RemoveInstalledPack(wi.Env, name); err != nil {
			return err
		}
		o.forgetHostInputs(ctx, wi.Env, o.Catalog[name].Pack)
	}
	if err := o.packRunbooksMerged(wi, name); err != nil {
		return err
	}
	o.emit(audit.Event{Type: "packs.changed", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: wi.Title, Data: map[string]any{"kind": wi.Kind, "pack": name}})
	if o.Hooks.PacksChanged == nil {
		return nil
	}
	return o.Hooks.PacksChanged(ctx, wi.Env)
}
