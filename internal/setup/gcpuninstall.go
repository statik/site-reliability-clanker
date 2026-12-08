package setup

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	sqladmin "google.golang.org/api/sqladmin/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
)

// GCPRemoveSteps are the steps of the removal on Google Cloud, in the order of the removal
// on AWS: the core stops first, so that it starts no runner, and the layers go before the
// home, whose core account they name.
var GCPRemoveSteps = []string{
	"Check this machine and the Google Cloud sign-in",
	"Stop the control plane",
	"Stop the runner jobs",
	"Destroy the layers of the environment",
	"Turn off the deletion protection of the database",
	"Delete the backups of the upgrades of the database",
	"Destroy the home of the control plane",
	"Delete the images of the core and the runner",
	"Find the final backup of the database",
	"Check that nothing is left",
}

// Uninstall removes everything that the installation on Google Cloud created and checks at
// the end that nothing with the label or the name of the environment is left. The final
// backup of the database stays, unless the person chose none.
func (i *GCPInstaller) Uninstall(ctx context.Context, in GCPInstallInput, report Report) error {
	r, err := i.begin(in, &report)
	if err != nil {
		return err
	}
	if _, err := os.Stat(r.home.jsonVars()); err != nil {
		return fmt.Errorf("the environment %s has no %s: it was not installed from this "+
			"machine, or its inputs are gone", in.Env, r.home.jsonVars())
	}
	err = r.steps(ctx, report, GCPRemoveSteps, []func(context.Context) error{
		r.removalPreflight, r.stopCore, r.stopRunners, r.destroyLayers, r.unprotectDatabase,
		r.deleteUpgradeBackups, r.destroyHome, r.deleteImages, r.findFinalBackup, r.prove})
	if err != nil {
		return err
	}
	r.record = gcpRecord{Env: in.Env, Project: r.vars.Project,
		FinalBackup: r.record.FinalBackup}
	if err := r.save(); err != nil {
		return err
	}
	r.log("The environment %s is removed: each step was checked. Its inputs stay in %s.",
		in.Env, r.home.jsonVars())
	if r.record.FinalBackup != "" {
		r.log("Cloud SQL keeps the final backup %s for 30 days.", r.record.FinalBackup)
	}
	r.out.Flush()
	return nil
}

// removalPreflight checks the sign-in, its permissions and OpenTofu, reads the outputs of the
// home stack from its state, which knows more than the record when a run stopped, and reads
// the state of each layer. A removal that the destroy of the layers would refuse stops
// here, before the core stops.
func (r *gcpRun) removalPreflight(ctx context.Context) error {
	if err := r.preflight(ctx); err != nil {
		return err
	}
	if err := r.checkRights(ctx, gcpsurvey.Removal); err != nil {
		return err
	}
	if err := r.readHomeOutputs(ctx); err != nil {
		return err
	}
	return r.checkLayers(ctx)
}

// readHomeOutputs reads the outputs of the home stack from its state into the record, when
// the state holds resources.
func (r *gcpRun) readHomeOutputs(ctx context.Context) error {
	resources, err := r.homeResources(ctx)
	if err != nil || len(resources) == 0 {
		return err
	}
	var outputs GCPHomeOutputs
	if err := r.stack.publicOutputs(ctx, &outputs); err != nil {
		return err
	}
	r.record.Outputs = outputs
	return r.save()
}

// homeResources prepares the copy of the stack and lists the resources of its state, or
// none when this machine has no state.
func (r *gcpRun) homeResources(ctx context.Context) ([]string, error) {
	if _, err := os.Stat(r.home.state()); err != nil {
		return nil, nil
	}
	if err := r.stack.prepare(ctx); err != nil {
		return nil, err
	}
	return r.stack.resources(ctx)
}

// removalVars are the inputs of the plans of the removal: no deletion protection, and the
// final backup unless the person chose none.
func (r *gcpRun) removalVars() []string {
	return []string{"-var=database_deletion_protection=false",
		"-var=database_final_backup=" + strconv.FormatBool(!r.in.NoFinalBackup)}
}

// databaseAddress is the address of the database of the core in the state.
const databaseAddress = "google_sql_database_instance.core"

// unprotectDatabase turns off the deletion protection of the database in Cloud SQL and in
// OpenTofu, and sets its final backup, with a plan of its own for the database only. The
// person confirmed the removal before this step.
func (r *gcpRun) unprotectDatabase(ctx context.Context) error {
	resources, err := r.homeResources(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(resources, databaseAddress) {
		r.log("The state holds no database: nothing to unprotect.")
		return nil
	}
	options := append([]string{"-target=" + databaseAddress}, r.removalVars()...)
	if err := r.stack.guarded(ctx, "the protection of the database", options); err != nil {
		return err
	}
	if r.in.NoFinalBackup {
		r.log("The database has no deletion protection and takes no final backup, as you " +
			"chose.")
		return nil
	}
	r.log("The database has no deletion protection. Cloud SQL takes a final backup when it " +
		"deletes it, and keeps it for 30 days.")
	return nil
}

// deleteUpgradeBackups deletes the on-demand backups that the upgrades took, before the
// database goes: Cloud SQL keeps them after the deletion of the instance until someone
// deletes them. The final backup that the destroy takes stays, as the person chose.
func (r *gcpRun) deleteUpgradeBackups(ctx context.Context) error {
	resources, err := r.homeResources(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(resources, databaseAddress) {
		r.log("The state holds no database: no backup of an upgrade to delete.")
		return nil
	}
	service, err := sqladmin.NewService(ctx, r.options("/sqladmin/")...)
	if err != nil {
		return fmt.Errorf("make the client of Cloud SQL: %w", err)
	}
	instance := cmp.Or(r.record.Outputs.Database, r.homePrefix())
	if err := r.pruneUpgradeBackups(ctx, service, instance, 0); err != nil {
		return err
	}
	r.log("No backup of an upgrade of %s is left.", instance)
	return nil
}

// deleteImages deletes the images of the core of the environment, which the installer made
// outside the state, and the runner images that it copied. The destroy removed the template
// and the jobs that used them.
func (r *gcpRun) deleteImages(ctx context.Context) error {
	images, err := r.compute(ctx)
	if err != nil {
		return err
	}
	names, err := r.environmentImages(ctx, images)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := r.deleteImage(ctx, images, name); err != nil {
			return err
		}
		r.log("Deleted the image %s of the core.", name)
	}
	r.record.Images, r.record.CheckedImages, r.record.CoreImage = nil, nil, ""
	if len(names) == 0 {
		r.log("The environment has no image of the core.")
	}
	if err := r.deleteRunnerImages(ctx); err != nil {
		return err
	}
	r.record.Runner, r.record.RunnerDigest = gcpRunnerImage{}, ""
	return r.save()
}

// destroyHome destroys the home stack through a guarded plan and checks that its state holds
// no resource.
func (r *gcpRun) destroyHome(ctx context.Context) error {
	resources, err := r.homeResources(ctx)
	if err != nil {
		return err
	}
	if len(resources) == 0 {
		r.log("The state of the home stack holds no resource.")
	} else {
		options := append([]string{"-destroy"}, r.removalVars()...)
		if err := r.stack.guarded(ctx, removalTitle, options); err != nil {
			return err
		}
		left, err := r.stack.resources(ctx)
		if err != nil {
			return err
		}
		if len(left) > 0 {
			return fmt.Errorf("the destroy ended, but the state still holds %d resources: %s",
				len(left), strings.Join(left, ", "))
		}
	}
	r.logDelegation()
	return nil
}

// logDelegation says which NS records to delete in the parent zone: a delegation to a zone
// that no longer exists lets someone else serve the names.
func (r *gcpRun) logDelegation() {
	outputs := r.record.Outputs
	if outputs.Domain == "" || len(outputs.NameServers) == 0 {
		return
	}
	r.log("Delete the NS records of %s in its parent zone now: %s. A delegation to a zone "+
		"that no longer exists lets someone else serve the names.", outputs.Domain,
		strings.Join(outputs.NameServers, ", "))
}

// findFinalBackup records the final backup that Cloud SQL took when it deleted the
// database. A missing backup is a warning: the database is gone already.
func (r *gcpRun) findFinalBackup(ctx context.Context) error {
	if r.in.NoFinalBackup {
		r.log("You chose no final backup of the database.")
		return nil
	}
	service, err := sqladmin.NewService(ctx, r.options("/sqladmin/")...)
	if err != nil {
		return fmt.Errorf("make the client of Cloud SQL: %w", err)
	}
	list, err := service.Backups.ListBackups("projects/" + r.vars.Project).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("list the backups of Cloud SQL: %w", err)
	}
	for _, backup := range list.Backups {
		if backup.Type == "FINAL" && backup.Instance == "clanker-"+r.in.Env+"-core" {
			r.record.FinalBackup = backup.Name
			r.log("Cloud SQL took the final backup %s (%s).", backup.Name,
				strings.ToLower(backup.State))
			return r.save()
		}
	}
	r.log("Warning: Cloud SQL lists no final backup of the database clanker-%s-core. The "+
		"database is deleted.", r.in.Env)
	return nil
}
