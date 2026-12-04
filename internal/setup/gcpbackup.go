package setup

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	sqladmin "google.golang.org/api/sqladmin/v1"
)

// upgradeBackupPrefix starts the description of each backup of the database that the
// installer takes before an upgrade replaces the core. The pruning and the removal find the
// backups of upgrades by it, and leave every other backup to Cloud SQL.
const upgradeBackupPrefix = "clanker upgrade: "

// backupTime limits the wait for a backup of the database.
const backupTime = 30 * time.Minute

// backupBeforeUpgrade takes an on-demand backup of the database when phase 2 replaces a core
// of an older image, as the installer on AWS takes a snapshot before an upgrade. It keeps
// the newest upgradeSnapshotsKept of them. A run that keeps its image takes none: Cloud SQL
// keeps its daily backups and the log of point-in-time recovery.
func (r *gcpRun) backupBeforeUpgrade(ctx context.Context) error {
	running, next := r.record.CoreImage, r.imagePath(r.imageName())
	if running == "" || running == next {
		r.log("The run does not replace a core of another image: it takes no backup of the " +
			"database. Cloud SQL keeps its daily backups and point-in-time recovery.")
		return nil
	}
	service, err := sqladmin.NewService(ctx, r.options("/sqladmin/")...)
	if err != nil {
		return fmt.Errorf("make the client of Cloud SQL: %w", err)
	}
	instance := r.record.Outputs.Database
	description := upgradeBackupPrefix + path.Base(running) + " to " + path.Base(next)
	runs, err := r.upgradeBackups(ctx, service, instance)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(runs, func(run *sqladmin.BackupRun) bool {
		return run.Description == description
	}) {
		if err := r.takeBackup(ctx, service, instance, description); err != nil {
			return err
		}
	}
	r.record.UpgradeBackup = description
	if err := r.save(); err != nil {
		return err
	}
	r.log("The backup \"%s\" of %s holds the database as the core of %s left it. Cloud SQL "+
		"restores it from the list of the backups of the instance.", description, instance,
		path.Base(running))
	return r.pruneUpgradeBackups(ctx, service, instance, upgradeSnapshotsKept)
}

// takeBackup takes an on-demand backup of the instance and waits until it is done.
func (r *gcpRun) takeBackup(ctx context.Context, service *sqladmin.Service, instance,
	description string) error {
	r.log("Taking the backup \"%s\" of the database %s.", description, instance)
	op, err := service.BackupRuns.Insert(r.vars.Project, instance,
		&sqladmin.BackupRun{Description: description}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("take a backup of the database %s: %w", instance, err)
	}
	return r.awaitSQL(ctx, service, op, "the backup of the database "+instance)
}

// awaitSQL waits until an operation of Cloud SQL is done, up to backupTime, and returns its
// error.
func (r *gcpRun) awaitSQL(ctx context.Context, service *sqladmin.Service,
	op *sqladmin.Operation, what string) error {
	var readErr error
	done, err := r.poll(ctx, int(backupTime/r.wait())+1, func(int) bool {
		if op.Status == "DONE" {
			return true
		}
		op, readErr = service.Operations.Get(r.vars.Project, op.Name).Context(ctx).Do()
		return readErr != nil || op.Status == "DONE"
	})
	switch {
	case err != nil:
		return err
	case readErr != nil:
		return fmt.Errorf("wait for %s: %w", what, readErr)
	case !done:
		return fmt.Errorf("%s did not end within %s. Run the installation again: it goes on "+
			"from this step", what, backupTime)
	case op.Error != nil && len(op.Error.Errors) > 0:
		return fmt.Errorf("%s failed: %s", what, op.Error.Errors[0].Message)
	}
	return nil
}

// upgradeBackups lists the backups of upgrades of the instance that succeeded, the newest
// first.
func (r *gcpRun) upgradeBackups(ctx context.Context, service *sqladmin.Service,
	instance string) ([]*sqladmin.BackupRun, error) {
	runs := []*sqladmin.BackupRun{}
	err := service.BackupRuns.List(r.vars.Project, instance).Pages(ctx,
		func(page *sqladmin.BackupRunsListResponse) error {
			for _, run := range page.Items {
				if run.Type == "ON_DEMAND" && strings.HasPrefix(run.Description,
					upgradeBackupPrefix) && run.Status == "SUCCESSFUL" {
					runs = append(runs, run)
				}
			}
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("list the backups of the database %s: %w", instance, err)
	}
	slices.SortFunc(runs, func(a, b *sqladmin.BackupRun) int {
		return strings.Compare(b.EndTime, a.EndTime)
	})
	return runs, nil
}

// pruneUpgradeBackups deletes the backups of upgrades of the instance except the newest
// keep. Another backup stays.
func (r *gcpRun) pruneUpgradeBackups(ctx context.Context, service *sqladmin.Service,
	instance string, keep int) error {
	runs, err := r.upgradeBackups(ctx, service, instance)
	if err != nil {
		return err
	}
	for _, run := range runs[min(keep, len(runs)):] {
		op, err := service.BackupRuns.Delete(r.vars.Project, instance, run.Id).Context(ctx).Do()
		if err == nil {
			err = r.awaitSQL(ctx, service, op, "the deletion of a backup")
		}
		if err != nil {
			return fmt.Errorf("delete the older backup \"%s\": %w", run.Description, err)
		}
		r.log("Deleted the older backup \"%s\".", run.Description)
	}
	return nil
}
