package orchestrator

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
)

// The release records of the application pack are in the platform repository, at
// pack.RecordPath. A record says whether its release changes the schema of the database.
// The core does not roll back a change to such a release by itself, and it warns the
// approver of a plan that lowers the version across one.

// rollbackRefusal returns why the core does not roll back the change of a work item whose
// verification failed, or "" when it rolls it back. It refuses when the pull request sets
// the version variable of the application to a release whose record says that it changed
// the database schema: the old release can fail on the new schema, or damage the data. It
// also refuses when it cannot read the change or the record, because it cannot tell, and
// for the changes of changeRefusal.
func (o *Orchestrator) rollbackRefusal(wi WorkItem) string {
	const next = "the control plane does not roll back; restore the backup from before " +
		"the apply (T3) or fix forward"
	if refusal := o.changeRefusal(wi); refusal != "" {
		return refusal
	}
	packs, err := o.checkedPacks(wi)
	if err != nil {
		return fmt.Sprintf("the control plane cannot tell whether the change altered the "+
			"database schema (%v); %s", err, next)
	}
	for _, app := range packs {
		if refusal := o.schemaRefusal(wi, app); refusal != "" {
			return refusal + "; " + next
		}
	}
	return ""
}

// changeRefusal returns why the core does not roll back a work item for what it changes,
// or "": a change of the rules of drift, whose rollback would undo what they keep or
// delegate under the old approvals, an update of the platform code, and the addition or the
// removal of a pack.
func (o *Orchestrator) changeRefusal(wi WorkItem) string {
	if change, err := o.rulesChange(wi); err != nil || change.Changed() {
		return "the control plane does not roll back a change of the rules of drift: the " +
			"rollback would undo what the rules keep or delegate under the old approvals. Fix " +
			"forward with a pull request"
	}
	switch wi.Kind {
	case KindPlatformUpdate:
		return "the control plane does not roll back an update of the platform code: its " +
			"pull request can change layers that the work item did not apply. Fix forward " +
			"with a pull request"
	case KindPackAdd:
		return "the control plane does not roll back the addition of an application: the " +
			"rollback would remove it and drop its database. Fix forward, or remove the " +
			"application with a work item"
	case KindPackRemove:
		return "the control plane does not roll back the removal of an application: its " +
			"database is dropped. Add the application again and restore its data"
	}
	return ""
}

// schemaRefusal returns why the core does not roll back the change of the version of one
// pack, or "".
func (o *Orchestrator) schemaRefusal(wi WorkItem, app pack.Pack) string {
	version, err := o.versionSet(wi, app)
	if err == nil && version != "" {
		var changed bool
		changed, err = o.changesSchema(wi.Commit, version, app)
		if err == nil && changed {
			return fmt.Sprintf("release %s of %s changed the database schema", version,
				app.Title)
		}
	}
	if err != nil {
		return fmt.Sprintf("the control plane cannot tell whether the change altered the "+
			"database schema of %s (%v)", app.Title, err)
	}
	return ""
}

// checkedPacks returns the packs whose versions a work item can change: its packs, or every
// pack of its environment when it changes shared code.
func (o *Orchestrator) checkedPacks(wi WorkItem) ([]pack.Pack, error) {
	if len(wi.Packs) > 0 {
		packs := []pack.Pack{}
		for _, name := range wi.Packs {
			if entry, ok := o.Catalog[name]; ok {
				packs = append(packs, entry.Pack)
			}
		}
		return packs, nil
	}
	if len(o.Catalog) == 0 {
		return []pack.Pack{o.App}, nil
	}
	installed, err := o.Packs(wi.Env)
	if err != nil {
		return nil, err
	}
	packs := []pack.Pack{}
	for _, p := range installed {
		packs = append(packs, p.Pack)
	}
	return packs, nil
}

// versionSet returns the release that the pull request of a work item sets the version
// variable of a pack to, or "" when the change does not set it.
func (o *Orchestrator) versionSet(wi WorkItem, app pack.Pack) (string, error) {
	after, err := o.versionAt(wi.Env, wi.Commit, app)
	if err != nil || after == "" {
		return "", err
	}
	before, err := o.versionAt(wi.Env, wi.BaseCommit, app)
	if err != nil || before == after {
		return "", err
	}
	return after, nil
}

// versionAt returns the value of the version variable of a pack in the terraform.tfvars of
// its layer at a commit, or "" when the file or the line is not there.
func (o *Orchestrator) versionAt(env, commit string, app pack.Pack) (string, error) {
	path := fmt.Sprintf("platform/stacks/%s/%s/terraform.tfvars", o.Envs[env].Cloud,
		app.Layer)
	content, err := o.Forge.ReadFile(PlatformRepo, commit, path)
	if errors.Is(err, forge.ErrFileNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s at %s: %w", path, commit, err)
	}
	line := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(app.VersionVariable) +
		`\s*=\s*(.*)$`)
	match := line.FindStringSubmatch(content)
	if match == nil {
		return "", nil
	}
	return strings.Trim(strings.TrimSpace(match[1]), `"`), nil
}

// changesSchema reports whether the record of a release of a pack at a commit of the
// platform repository says that the release changes the database schema. A release with no
// record does not.
func (o *Orchestrator) changesSchema(commit, version string, app pack.Pack) (bool, error) {
	if !pack.IsRelease(version) {
		return false, nil
	}
	path := app.RecordPath(version)
	raw, err := o.Forge.ReadFile(PlatformRepo, commit, path)
	if errors.Is(err, forge.ErrFileNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the record %s: %w", path, err)
	}
	record, err := pack.ParseRecord([]byte(raw))
	if err != nil {
		return false, fmt.Errorf("the record %s: %w", path, err)
	}
	return *record.SchemaChange, nil
}

// versionWarnings warns the approver of a plan of the application layer that lowers the
// version of a pack across a release whose record, at the commit of the work item, says
// that it changed the database schema. A drift plan does that after an upgrade whose apply
// failed in a migration: main still names the old release, and the new one runs.
func (o *Orchestrator) versionWarnings(wi WorkItem, planJSON []byte) ([]string, error) {
	packs, err := o.checkedPacks(wi)
	if err != nil {
		return nil, err
	}
	warnings := []string{}
	for _, app := range packs {
		found, err := o.packWarnings(wi, planJSON, app)
		if err != nil {
			return nil, err
		}
		warnings = append(warnings, found...)
	}
	if len(warnings) == 0 {
		return nil, nil
	}
	return warnings, nil
}

// packWarnings is versionWarnings for one pack.
func (o *Orchestrator) packWarnings(wi WorkItem, planJSON []byte, app pack.Pack) ([]string,
	error) {
	running, planned, err := planfacts.OutputChange(planJSON, app.VersionVariable)
	if err != nil || !pack.Newer(running, planned) {
		return nil, err
	}
	dir := app.RecordsDir()
	entries, err := o.Forge.Tree(PlatformRepo, wi.Commit, dir)
	if errors.Is(err, forge.ErrDirectoryNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the release records in %s: %w", dir, err)
	}
	crossed := []string{}
	for _, entry := range entries {
		version, isRecord := strings.CutSuffix(entry.Name, ".json")
		if !isRecord || !pack.Newer(version, planned) || pack.Newer(version, running) {
			continue
		}
		changed, err := o.changesSchema(wi.Commit, version, app)
		if err != nil {
			return nil, err
		}
		if changed {
			crossed = append(crossed, version)
		}
	}
	if len(crossed) == 0 {
		return nil, nil
	}
	releases := "release " + crossed[0] + ", which"
	if len(crossed) > 1 {
		releases = "releases " + strings.Join(crossed, ", ") + ", which each"
	}
	return []string{fmt.Sprintf("This plan lowers %s from %s to %s across %s changed the "+
		"database schema. Release %s can fail on the newer schema or damage the data. "+
		"Restore the backup from before the upgrade (T3) or fix forward instead.",
		app.VersionVariable, running, planned, releases, planned)}, nil
}
