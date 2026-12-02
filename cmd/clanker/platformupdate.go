package main

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
)

// platformUpdates brings the platform code of this release into the forge of environment
// env. It first finishes each pull request of a release that an earlier start opened and
// left without a work item. Then it opens the pull request of this release when its
// platform code differs from the release that the core imported last. It returns what it
// did, also when it fails part of the way.
func platformUpdates(orch *orchestrator.Orchestrator, source fs.FS, app pack.Pack,
	env string) ([]orchestrator.PlatformUpdate, error) {
	updates, err := orch.FinishReleases(env)
	if err != nil {
		return updates, err
	}
	tree, err := platformRelease(source, app)
	if err != nil {
		return updates, err
	}
	update, found, err := orch.ProposeRelease(env, version, tree)
	if found {
		updates = append(updates, update)
	}
	return updates, err
}

// updatePlatformCode runs platformUpdates at the start of the core and plans each new work
// item in the background. A failure does not stop the core: the log, the audit log and a
// finding for a person say what failed.
func updatePlatformCode(ctx context.Context, c *components, o options) {
	updates, err := platformUpdates(c.orch, o.source, o.app, o.env)
	for _, update := range updates {
		followUpdate(ctx, c, o.env, update)
	}
	if err != nil {
		reportUpdateFailure(c, o.env, err)
	}
}

// followUpdate plans the work item of the pull request of a release. When the pull
// request merged without a plan and has conflicts, no approver sees them, so a finding
// names them for a person.
func followUpdate(ctx context.Context, c *components, env string,
	update orchestrator.PlatformUpdate) {
	slog.Info("the platform code of a release is in a pull request", "pr", update.Pull.ID,
		"title", update.Pull.Title, "work_item", update.WorkItem.ID, "merged", update.Merged)
	if update.WorkItem.State == orchestrator.StateDrafting {
		go func() {
			if _, err := c.orch.PlanWorkItem(context.WithoutCancel(ctx),
				update.WorkItem.ID); err != nil {
				slog.Error("plan the update of the platform code", "work_item",
					update.WorkItem.ID, "error", err)
			}
		}()
	}
	if !update.Merged || len(update.Conflicts) == 0 {
		return
	}
	finding := detect.Finding{Detector: "platform-update", Env: env,
		Key: fmt.Sprintf("platform-update-conflicts:%s:%s", env, update.Pull.Branch),
		Title: fmt.Sprintf("Pull request #%d kept the version of main of %s; bring the "+
			"release changes to them in a new pull request", update.Pull.ID,
			strings.Join(update.Conflicts, ", ")),
		Detail: map[string]any{"kind": "platform-update-conflicts", "pr": update.Pull.ID,
			"conflicts": update.Conflicts}}
	if err := c.detector.OpenForPerson(finding); err != nil {
		slog.Error("record the conflicts of the update of the platform code", "error", err)
	}
}

// reportUpdateFailure writes a failure of the update of the platform code into the log, the
// audit log and a finding for a person, which the dashboard shows with the open findings.
func reportUpdateFailure(c *components, env string, cause error) {
	slog.Error("bring the platform code of this release into the forge", "release", version,
		"error", cause)
	if _, err := c.log.Append(audit.Event{Type: "platform.update_failed",
		Actor: forge.ReleaseAuthor, Env: env,
		Summary: fmt.Sprintf("The core could not bring the platform code of release %s "+
			"into the forge: %v", version, cause),
		Data: map[string]any{"release": version, "error": cause.Error()}}); err != nil {
		slog.Error("record the failure of the update of the platform code", "error", err)
	}
	finding := detect.Finding{Detector: "platform-update", Env: env,
		Key: fmt.Sprintf("platform-update-failed:%s:%s", env, version),
		Title: fmt.Sprintf("The core could not bring the platform code of release %s into "+
			"the forge: %v", version, cause),
		Detail: map[string]any{"kind": "platform-update-failed", "release": version,
			"error": cause.Error()}}
	if err := c.detector.OpenForPerson(finding); err != nil {
		slog.Error("record the failure of the update of the platform code", "error", err)
	}
}
