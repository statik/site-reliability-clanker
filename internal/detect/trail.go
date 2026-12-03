package detect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// TrailQuery names the STS session of an apply grant, and the time of the apply.
type TrailQuery struct {
	Env      string
	WorkItem string
	Grant    string
	From     time.Time
	To       time.Time
}

// TrailDetector is the detector of the calls of an apply that the permission table does
// not list.
const TrailDetector = "permission-trail"

// TableGapKind is the kind of the finding of an action that the permission table lacks.
const TableGapKind = "permission-table-gap"

// trailAttempts is the number of lookups of the trail of one apply. A lookup that fails,
// or that finds no call yet, is made again orchestrator.TrailDelay later.
const trailAttempts = 3

// trailCheck is one apply whose trail the detector reads: a row of trail_checks.
type trailCheck struct {
	job       int64
	workItem  string
	env       string
	layer     string
	grant     string
	commit    string
	startedAt string
	endedAt   string
	attempts  int
}

// RunTrails reads the trails of the applies that are due on an interval until ctx ends.
func (d *Detector) RunTrails(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := d.CheckTrails(ctx); err != nil {
				d.Audit.MustAppend(audit.Event{Type: "detector.failed",
					Actor: "detector:" + TrailDetector, Summary: err.Error()})
			}
		}
	}
}

// CheckTrails reads, for each apply whose trail is due, the calls of its STS session from
// the trail of the cloud, and opens a finding for each action that the permission table
// does not list, also for each call that a service made with the rights of the session.
// Without the hook Trail it does nothing.
func (d *Detector) CheckTrails(ctx context.Context) error {
	if d.Trail == nil {
		return nil
	}
	checks, err := d.dueTrails()
	if err != nil {
		return err
	}
	var failures []error
	for _, check := range checks {
		if err := d.checkTrail(ctx, check); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (d *Detector) dueTrails() ([]trailCheck, error) {
	rows, err := d.DB.Query(`SELECT job, work_item, env, layer, grant_id, commit_sha,
		started_at, ended_at, attempts FROM trail_checks WHERE state = 'waiting' AND due_at <= $1
		ORDER BY job`, store.FormatTime(d.Clock.Now()))
	if err != nil {
		return nil, fmt.Errorf("list the trails that are due: %w", err)
	}
	defer rows.Close()
	var checks []trailCheck
	for rows.Next() {
		var c trailCheck
		if err := rows.Scan(&c.job, &c.workItem, &c.env, &c.layer, &c.grant, &c.commit,
			&c.startedAt, &c.endedAt, &c.attempts); err != nil {
			return nil, fmt.Errorf("read a trail that is due: %w", err)
		}
		checks = append(checks, c)
	}
	return checks, rows.Err()
}

// checkTrail reads the trail of one apply. CloudTrail can deliver an event late, so a lookup
// that finds no call is made again, as a lookup that fails is, until the last attempt. It
// returns an error only when it cannot record the outcome.
func (d *Detector) checkTrail(ctx context.Context, check trailCheck) error {
	calls, gaps, err := d.trailGaps(ctx, check)
	last := check.attempts+1 >= trailAttempts
	switch {
	case err != nil && !last:
		return d.retryTrail(check, err.Error())
	case err != nil:
		return d.endTrail(check, "failed", err.Error(), calls, nil)
	case len(calls) == 0 && !last:
		return d.retryTrail(check, "CloudTrail has no call of the session yet")
	}
	d.openGaps(check, gaps)
	return d.endTrail(check, "done", "", calls, gaps)
}

// trailGaps reads the calls of the session of the apply and the actions among them that the
// permission table does not list.
func (d *Detector) trailGaps(ctx context.Context, check trailCheck) ([]permtable.Call,
	[]permtable.Gap, error) {
	calls, err := d.Trail(ctx, TrailQuery{Env: check.env, WorkItem: check.workItem,
		Grant: check.grant, From: store.ParseTime(check.startedAt).Add(-time.Minute),
		To: store.ParseTime(check.endedAt).Add(time.Minute)})
	if err != nil {
		return nil, nil, err
	}
	tables, err := d.permissionTables(check.commit)
	if err != nil {
		return calls, nil, err
	}
	return calls, permtable.Unlisted(check.layer, calls, tables...), nil
}

// permissionTables reads the permission table at the commit of the apply and on main. An
// action that one of them lists is no gap: main can list an action that the commit did not
// yet, and the commit of a pull request that is not merged can list one that main does not.
// A ref without the table is left out.
func (d *Detector) permissionTables(commit string) ([]permtable.Table, error) {
	var tables []permtable.Table
	for _, ref := range []string{commit, "main"} {
		text, err := d.Forge.ReadFile(orchestrator.PlatformRepo, ref, permtable.Path)
		if err != nil {
			continue
		}
		table, err := permtable.Parse([]byte(text), permtable.Path)
		if err != nil {
			return nil, fmt.Errorf("the permission table at %s: %w", ref, err)
		}
		tables = append(tables, table)
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("the platform repository has no permission table %s at %s "+
			"or on main", permtable.Path, commit)
	}
	return tables, nil
}

// openGaps opens a finding for a person for each action that the table lacks. The finding
// of an action of a layer of an environment opens once; its detail names the apply that
// called it first. It has no work item: the work item that handles it is the change that
// adds the action to the table.
func (d *Detector) openGaps(check trailCheck, gaps []permtable.Gap) {
	for _, gap := range gaps {
		first := gap.Calls[0]
		finding := Finding{Detector: TrailDetector, Env: check.env,
			Key:   fmt.Sprintf("%s:%s:%s:%s", TableGapKind, check.env, check.layer, gap.Action),
			Title: gapTitle(check, gap),
			Detail: map[string]any{"kind": TableGapKind, "layer": check.layer,
				"action": gap.Action, "work_item": check.workItem, "job": check.job,
				"grant": check.grant, "commit": check.commit, "calls": len(gap.Calls),
				"event": first}}
		if err := d.OpenForPerson(finding); err != nil {
			d.Audit.MustAppend(audit.Event{Type: "detector.failed",
				Actor: "detector:" + TrailDetector, Env: check.env, WorkItem: check.workItem,
				Summary: err.Error()})
		}
	}
}

func gapTitle(check trailCheck, gap permtable.Gap) string {
	title := fmt.Sprintf("The apply of %s for %s called %s, which the permission table "+
		"does not list", check.layer, check.workItem, gap.Action)
	if first := gap.Calls[0]; first.InvokedBy != "" {
		title += " (" + first.InvokedBy + " called it with the rights of the applier)"
	}
	return title
}

// retryTrail makes the next lookup of a trail due orchestrator.TrailDelay from now.
func (d *Detector) retryTrail(check trailCheck, reason string) error {
	due := store.FormatTime(d.Clock.Now().Add(orchestrator.TrailDelay))
	if _, err := d.DB.Exec(`UPDATE trail_checks SET attempts = attempts + 1, due_at = $1,
		error = $2 WHERE job = $3`, due, reason, check.job); err != nil {
		return fmt.Errorf("record the next lookup of the trail of job %d: %w", check.job, err)
	}
	return nil
}

// endTrail records the end of the check of a trail and its audit event.
func (d *Detector) endTrail(check trailCheck, state, reason string, calls []permtable.Call,
	gaps []permtable.Gap) error {
	actions := []string{}
	for _, gap := range gaps {
		actions = append(actions, gap.Action)
	}
	unlisted, _ := json.Marshal(actions)
	if _, err := d.DB.Exec(`UPDATE trail_checks SET state = $1, attempts = attempts + 1,
		error = $2, calls = $3, unlisted = $4 WHERE job = $5`, state, reason, len(calls),
		string(unlisted), check.job); err != nil {
		return fmt.Errorf("record the end of the check of the trail of job %d: %w",
			check.job, err)
	}
	event := audit.Event{Type: "trail.checked", Actor: "detector:" + TrailDetector,
		Env: check.env, Layer: check.layer, WorkItem: check.workItem,
		Summary: fmt.Sprintf("CloudTrail shows %d calls of the apply of %s; the permission "+
			"table does not list %d of their actions", len(calls), check.layer, len(actions)),
		Data: map[string]any{"job": check.job, "grant": check.grant, "calls": len(calls),
			"unlisted": actions}}
	if state == "failed" {
		event.Type = "trail.check_failed"
		event.Summary = fmt.Sprintf("The core could not read the calls of the apply of %s "+
			"from CloudTrail: %s", check.layer, reason)
		event.Data["error"] = reason
	}
	_, err := d.Audit.Append(event)
	return err
}
