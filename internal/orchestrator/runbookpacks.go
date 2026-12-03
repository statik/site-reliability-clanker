package orchestrator

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
)

// The runbooks of each pack are in jobs/<pack>/ of the runbooks repository (docs/PACKS.md
// C.8). The repository takes no pull request: the core commits the runbooks of a pack when
// its addition merges, the ones that the pull request of the addition showed below
// apps/<name>/runbooks/ and that its approval covered, and takes them away when its removal
// merges. A runbooks repository from before several packs has the runbooks of its one pack
// in jobs/; MigrateRunbooks moves them.

// runbooksAuthor is the author of the commits of the core in the runbooks repository.
const runbooksAuthor = "clanker-runbooks"

// packRunbooksDir is the directory of the runbooks of a pack in the platform repository,
// which the pull request of its addition adds: apps/<name>/runbooks.
func packRunbooksDir(packName string) string {
	return path.Join(pack.Pack{Name: packName}.PlatformDir(), "runbooks")
}

// MigrateRunbooks moves the runbooks of a runbooks repository from before several packs,
// jobs/<name>.json and jobs/<name>.sh, to jobs/<first>/ in one commit, with their standing
// approvals and the work items of their runs. first is the first installed pack of the
// environment, whose runbooks they are. A repository with the new layout does not change. A
// run that waits for a decision keeps the commit of its request, in the old layout: it fails
// when it starts, with the reason, and runs again from the head.
func (o *Orchestrator) MigrateRunbooks(first string) error {
	move, err := o.flatRunbooks(first)
	if err != nil || len(move.deletes) == 0 {
		return err
	}
	commit, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: runbooksAuthor, Files: move.files, Deletes: move.deletes,
		Message: fmt.Sprintf("Move the runbooks of %s to %s/%s/", first, RunbookJobsDir, first)})
	if err != nil {
		return fmt.Errorf("move the runbooks to %s/%s/: %w", RunbookJobsDir, first, err)
	}
	if err := o.migrateRunbookRows(first, move.names); err != nil {
		return err
	}
	o.emit(audit.Event{Type: "runbooks.moved", Actor: "orchestrator",
		Summary: fmt.Sprintf("The runbooks of %s moved to %s/%s/", first, RunbookJobsDir, first),
		Data:    map[string]any{"pack": first, "runbooks": move.names, "commit": commit}})
	return nil
}

// runbookMove is the move of the runbooks in jobs/ to the directory of a pack: the files at
// their new paths, the old paths, and the names of the runbooks.
type runbookMove struct {
	files   map[string]string
	deletes []string
	names   []string
}

// flatRunbooks returns the move of the files directly in jobs/ at the head of main to
// jobs/<first>/. A repository with the new layout has none.
func (o *Orchestrator) flatRunbooks(first string) (runbookMove, error) {
	head, err := o.Forge.Head(RunbooksRepo, "main")
	if err != nil {
		return runbookMove{}, fmt.Errorf("find the runbooks: %w", err)
	}
	entries, err := o.Forge.Tree(RunbooksRepo, head, RunbookJobsDir)
	if err != nil {
		return runbookMove{}, fmt.Errorf("list the runbooks: %w", err)
	}
	move := runbookMove{files: map[string]string{}}
	for _, entry := range entries {
		if entry.Type != "blob" {
			continue
		}
		old := path.Join(RunbookJobsDir, entry.Name)
		if move.files[path.Join(RunbookJobsDir, first, entry.Name)], err = o.Forge.ReadFile(
			RunbooksRepo, head, old); err != nil {
			return runbookMove{}, fmt.Errorf("read %s: %w", old, err)
		}
		move.deletes = append(move.deletes, old)
		if name, isDefinition := strings.CutSuffix(entry.Name, ".json"); isDefinition {
			move.names = append(move.names, name)
		}
	}
	return move, nil
}

// migrateRunbookRows gives the standing approvals of the runbooks and the work items of
// their runs the name of the first pack.
func (o *Orchestrator) migrateRunbookRows(first string, names []string) error {
	tx, err := o.DB.Begin()
	if err != nil {
		return fmt.Errorf("move the standing approvals: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a rollback after the commit does nothing
	for _, name := range names {
		for _, prefix := range []string{"standing_approval.", "standing_approval_at."} {
			if _, err := tx.Exec(`UPDATE kv SET key = $1 WHERE key = $2`,
				prefix+first+"/"+name, prefix+name); err != nil {
				return fmt.Errorf("move the standing approval of %s: %w", name, err)
			}
		}
	}
	packs, err := json.Marshal([]string{first})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE work_items SET kind = $1 || substr(kind, $2), packs = $3
		WHERE kind LIKE 'runbook:%' AND kind NOT LIKE 'runbook:%/%'`,
		runbookKindPrefix+first+"/", len(runbookKindPrefix)+1, string(packs)); err != nil {
		return fmt.Errorf("name the pack of the runs of the runbooks: %w", err)
	}
	return tx.Commit()
}

// addPackRunbooks commits the runbooks of an added pack to jobs/<pack>/ of the runbooks
// repository: the files below apps/<pack>/runbooks/ at the commit that the addition
// approved. A pack without runbooks commits nothing.
func (o *Orchestrator) addPackRunbooks(wi WorkItem, packName string) error {
	commit := cmp.Or(wi.Commit, "main")
	tree, err := o.Forge.Files(PlatformRepo, commit, packRunbooksDir(packName))
	if err != nil {
		return fmt.Errorf("read the runbooks of %s at %s: %w", packName, commit, err)
	}
	files := map[string]string{}
	err = fs.WalkDir(tree, packRunbooksDir(packName), func(name string, entry fs.DirEntry,
		err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(tree, name)
		files[path.Join(RunbookJobsDir, packName, path.Base(name))] = string(data)
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the runbooks of %s: %w", packName, err)
	}
	if len(files) == 0 {
		return nil
	}
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: runbooksAuthor, Files: files,
		Message: fmt.Sprintf("Add the runbooks of %s, approved in %s", packName,
			wi.ID)}); err != nil {
		return fmt.Errorf("commit the runbooks of %s: %w", packName, err)
	}
	o.emit(audit.Event{Type: "runbooks.added", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("The runbooks of %s are in %s/%s/", packName,
			RunbookJobsDir, packName),
		Data: map[string]any{"pack": packName, "files": slices.Sorted(maps.Keys(files))}})
	return nil
}

// removePackRunbooks takes the runbooks of a removed pack out of the runbooks repository,
// with their standing approvals, when no environment has the pack any more.
func (o *Orchestrator) removePackRunbooks(wi WorkItem, packName string) error {
	still, err := o.packInstalledAnywhere(packName)
	if err != nil || still {
		return err
	}
	deletes, revoked, err := o.dropPackRunbooks(packName)
	if err != nil || len(deletes) == 0 {
		return err
	}
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: runbooksAuthor, Deletes: deletes,
		Message: fmt.Sprintf("Remove the runbooks of %s, removed in %s", packName,
			wi.ID)}); err != nil {
		return fmt.Errorf("remove the runbooks of %s: %w", packName, err)
	}
	o.emit(audit.Event{Type: "runbooks.removed", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("The runbooks of %s are gone", packName),
		Data: map[string]any{"pack": packName, "files": deletes,
			"standing_approvals_revoked": revoked}})
	return nil
}

// dropPackRunbooks drops the standing approvals of the runbooks of a pack, and returns the
// files of those runbooks and the names of the runbooks whose approval it dropped.
func (o *Orchestrator) dropPackRunbooks(packName string) ([]string, []string, error) {
	definitions, err := o.Runbooks()
	if err != nil {
		return nil, nil, err
	}
	deletes, revoked := []string{}, []string{}
	for _, definition := range definitions {
		if definition.Pack != packName {
			continue
		}
		deletes = append(deletes, runbookPath(packName, definition.Name, ".json"),
			runbookPath(packName, definition.Name, ".sh"))
		signer, err := o.dropStandingApproval(packName, definition.Name)
		if err != nil {
			return nil, nil, err
		}
		if signer != "" {
			revoked = append(revoked, definition.Name)
		}
	}
	return deletes, revoked, nil
}

// packRunbooksMerged commits the runbooks of a pack whose addition merged, or takes them
// away when its removal merged.
func (o *Orchestrator) packRunbooksMerged(wi WorkItem, packName string) error {
	if wi.Kind == KindPackAdd {
		return o.addPackRunbooks(wi, packName)
	}
	return o.removePackRunbooks(wi, packName)
}

// packInstalledAnywhere reports whether an environment of this core has the pack installed.
func (o *Orchestrator) packInstalledAnywhere(packName string) (bool, error) {
	for env := range o.Envs {
		installed, err := o.InstalledPacks(env)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(installed, func(p InstalledPack) bool {
			return p.Name == packName
		}) {
			return true, nil
		}
	}
	return false, nil
}
