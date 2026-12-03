package detect

import (
	"context"
	"fmt"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// LicenceKind is the kind of the finding that a host pack needs a licence (docs/PACKS.md
// E.9 and E.12). It goes to a person: no role of the agent handles it, no incident opens and
// no runbook restarts the pack.
const LicenceKind = "pack-licence"

// CheckLicences opens a finding for a person for each installed host pack of env that runs
// without a licence and that nobody gave one yet. One finding opens for each addition of the
// pack. "Give a licence" links it to the work item that brings the licence to the host,
// which closes it when it ends.
func (d *Detector) CheckLicences(ctx context.Context, env string) error {
	return d.eachPack(ctx, env, (*Detector).checkLicenceOfPack)
}

// checkLicenceOfPack is CheckLicences for the pack of the detector.
func (d *Detector) checkLicenceOfPack(_ context.Context, env string) error {
	app := d.App
	licence, takes, err := orchestrator.HostLicence(d.DB, env, app)
	if err != nil || !takes || !licence.Needed || len(licence.Given) > 0 {
		return err
	}
	installed, err := d.Orch.InstalledPacks(env)
	if err != nil {
		return err
	}
	added := ""
	for _, row := range installed {
		if row.Name == app.Name {
			added = row.WorkItem
		}
	}
	return d.OpenForPerson(Finding{Detector: "licence", Env: env,
		Key: orchestrator.LicenceFindingKey(env, app.Name, added),
		Title: fmt.Sprintf("%s in %s needs a licence: it runs, and answers 402 until a "+
			"person gives one", app.Title, env),
		Detail: map[string]any{"kind": LicenceKind, "pack": app.Name,
			"status": licence.Status, "action": "Give a licence"}})
}
