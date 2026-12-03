package orchestrator

import (
	"fmt"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// TrailDelay is how long the core waits after an apply before it reads the calls of the
// apply from CloudTrail. CloudTrail delivers most events within 5 minutes, and some take up
// to about 15.
const TrailDelay = 15 * time.Minute

// awaitTrail records that the calls of an apply job on AWS are due to be read from
// CloudTrail TrailDelay after the end of the job. The detector reads them. Only an apply
// under a session of STS has a trail: on AWS with a credential issuer.
func (o *Orchestrator) awaitTrail(wi WorkItem, layer, grantID string, job Job) {
	if o.Envs[wi.Env].Cloud != awsCloud || !o.Broker.HasIssuer() {
		return
	}
	ended := o.Clock.Now()
	_, err := o.DB.Exec(`INSERT INTO trail_checks (job, work_item, env, layer, grant_id,
		commit_sha, started_at, ended_at, due_at, state)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'waiting') ON CONFLICT (job) DO NOTHING`,
		job.ID, wi.ID, wi.Env, layer, grantID, wi.Commit, job.StartedAt,
		store.FormatTime(ended), store.FormatTime(ended.Add(TrailDelay)))
	if err != nil {
		o.emit(audit.Event{Type: "trail.check_failed", Actor: "orchestrator", Env: wi.Env,
			Layer: layer, WorkItem: wi.ID,
			Summary: fmt.Sprintf("The core will not read the calls of the apply of %s from "+
				"CloudTrail: %v", layer, err),
			Data: map[string]any{"job": job.ID, "grant": grantID, "error": err.Error()}})
	}
}
