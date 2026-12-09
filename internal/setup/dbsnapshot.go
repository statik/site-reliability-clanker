package setup

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/statik/site-reliability-clanker/internal/price"
)

// upgradeSnapshotsKept is how many snapshots of the database from upgrades the installer
// keeps: the newest ones.
const upgradeSnapshotsKept = 3

// databaseSnapshotTries is how many times the installer reads a snapshot while it waits for it: 60
// minutes at the usual pause of 10 seconds.
const databaseSnapshotTries = 360

// The kinds of snapshot of the database that the installer takes, as their names begin
// after clanker-<env>-core-.
const (
	upgradeKind = "upgrade"
	finalKind   = "final"
)

// snapshotPrefix returns the start of the names of the snapshots of one kind of the
// database of an environment.
func snapshotPrefix(env, kind string) string { return databaseID(env) + "-" + kind + "-" }

// notIdentifier matches what an identifier of RDS cannot hold.
var notIdentifier = regexp.MustCompile(`[^a-z0-9]+`)

// identifierPart turns a release into a part of an identifier of RDS: lowercase letters,
// digits and single hyphens.
func identifierPart(text string) string {
	return strings.Trim(notIdentifier.ReplaceAllString(strings.ToLower(text), "-"), "-")
}

// snapshotTime is the time in the name of a snapshot, in UTC to the second.
func snapshotTime(at time.Time) string { return at.UTC().Format("20060102-150405") }

// dbSnapshot reads a snapshot of RDS by its identifier, and reports whether it exists.
func (a AWS) dbSnapshot(ctx context.Context, id string) (rdstypes.DBSnapshot, bool, error) {
	client, err := sdkClient(ctx, a, "", newRDS)
	if err != nil {
		return rdstypes.DBSnapshot{}, false, err
	}
	answer, err := client.DescribeDBSnapshots(ctx, &rds.DescribeDBSnapshotsInput{
		DBSnapshotIdentifier: aws.String(id)})
	if apiCode(err) == "DBSnapshotNotFound" {
		return rdstypes.DBSnapshot{}, false, nil
	}
	if err != nil {
		return rdstypes.DBSnapshot{}, false, a.sdkFailure(err)
	}
	if len(answer.DBSnapshots) != 1 {
		return rdstypes.DBSnapshot{}, false, fmt.Errorf("RDS gave %d snapshots for the "+
			"identifier %s", len(answer.DBSnapshots), id)
	}
	return answer.DBSnapshots[0], true, nil
}

// dbSnapshots lists the snapshots of RDS of a DB instance, of one type, or of each type
// with "".
func (a AWS) dbSnapshots(ctx context.Context, instance, kind string) ([]rdstypes.DBSnapshot,
	error) {
	client, err := sdkClient(ctx, a, "", newRDS)
	if err != nil {
		return nil, err
	}
	input := &rds.DescribeDBSnapshotsInput{DBInstanceIdentifier: aws.String(instance)}
	if kind != "" {
		input.SnapshotType = aws.String(kind)
	}
	found := []rdstypes.DBSnapshot{}
	pages := rds.NewDescribeDBSnapshotsPaginator(client, input)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		found = append(found, page.DBSnapshots...)
	}
	return found, nil
}

// createDBSnapshot starts a manual snapshot of a DB instance, with tags.
func (a AWS) createDBSnapshot(ctx context.Context, instance, id string,
	tags map[string]string) error {
	client, err := sdkClient(ctx, a, "", newRDS)
	if err != nil {
		return err
	}
	_, err = client.CreateDBSnapshot(ctx, &rds.CreateDBSnapshotInput{
		DBInstanceIdentifier: aws.String(instance), DBSnapshotIdentifier: aws.String(id),
		Tags: rdsTags(tags)})
	return a.sdkFailure(err)
}

// deleteDBSnapshot deletes a manual snapshot.
func (a AWS) deleteDBSnapshot(ctx context.Context, id string) error {
	client, err := sdkClient(ctx, a, "", newRDS)
	if err != nil {
		return err
	}
	_, err = client.DeleteDBSnapshot(ctx, &rds.DeleteDBSnapshotInput{
		DBSnapshotIdentifier: aws.String(id)})
	return a.sdkFailure(err)
}

// rdsTags turns tags into tags of RDS, sorted by key.
func rdsTags(tags map[string]string) []rdstypes.Tag {
	list := []rdstypes.Tag{}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		list = append(list, rdstypes.Tag{Key: aws.String(key), Value: aws.String(tags[key])})
	}
	return list
}

// snapshotTags are the tags of a snapshot that the installer takes: the required tags and
// the tag of the environment, as the home stack gives every resource.
func (r *installRun) snapshotTags() map[string]string {
	tags := maps.Clone(r.vars.Tags)
	if tags == nil {
		tags = map[string]string{}
	}
	tags[planTagKey] = r.in.Env
	return tags
}

// takeSnapshot takes a manual snapshot of the database of the environment with an
// identifier, unless it exists, and waits until it is available.
func (r *installRun) takeSnapshot(ctx context.Context, id string) (rdstypes.DBSnapshot,
	error) {
	_, found, err := r.aws.dbSnapshot(ctx, id)
	if err != nil {
		return rdstypes.DBSnapshot{}, fmt.Errorf("read the snapshot %s: %w", id, err)
	}
	if !found {
		// RDS takes a snapshot only of an available database, not while it backs up or
		// changes.
		if _, err := r.settledDatabase(ctx, databaseID(r.in.Env)); err != nil {
			return rdstypes.DBSnapshot{}, err
		}
		if err := r.aws.createDBSnapshot(ctx, databaseID(r.in.Env), id,
			r.snapshotTags()); err != nil {
			return rdstypes.DBSnapshot{}, fmt.Errorf("take the snapshot %s of the database: %w",
				id, err)
		}
		r.log("RDS takes the snapshot %s of the database %s. The installer waits until it is "+
			"available.", id, databaseID(r.in.Env))
	}
	var snapshot rdstypes.DBSnapshot
	available, err := r.poll(ctx, databaseSnapshotTries, func() (bool, error) {
		var err error
		snapshot, _, err = r.aws.dbSnapshot(ctx, id)
		status := aws.ToString(snapshot.Status)
		if err == nil && status == "failed" {
			err = fmt.Errorf("RDS reports the snapshot %s as failed", id)
		}
		return status == "available", err
	})
	if err != nil {
		return snapshot, err
	}
	if !available {
		return snapshot, fmt.Errorf("the snapshot %s is still %s after 60 minutes. Run again: "+
			"the step waits for the same snapshot", id, aws.ToString(snapshot.Status))
	}
	return snapshot, nil
}

// snapshotBeforeUpgrade takes a manual snapshot of the database before phase 2 of a run
// that changes the release of the core, whose new core can change the schema. Its name
// holds the two releases and the time, and the record keeps it until the run ends, so a
// run after a failure waits for the same snapshot. The installer keeps the newest
// upgradeSnapshotsKept of them. A run of the release that runs takes none.
func (r *installRun) snapshotBeforeUpgrade(ctx context.Context) error {
	running := r.record.runningRelease()
	if running == "" || running == r.release {
		r.log("The run keeps the release of the control plane: it takes no snapshot of the " +
			"database. RDS keeps its automatic backups.")
		return nil
	}
	prefix := snapshotPrefix(r.in.Env, upgradeKind) + identifierPart(running) + "-to-" +
		identifierPart(r.release) + "-"
	if !strings.HasPrefix(r.record.UpgradeSnapshot, prefix) {
		r.record.UpgradeSnapshot = prefix + snapshotTime(time.Now())
		if err := r.save(); err != nil {
			return err
		}
	}
	id := r.record.UpgradeSnapshot
	if _, err := r.takeSnapshot(ctx, id); err != nil {
		return err
	}
	r.log("The snapshot %s holds the database as %s left it. To check that it restores: "+
		"clanker restore-drill --cloud aws --env %s --snapshot %s. To go back to it, see "+
		"\"Restore the database\" in the README of the home stack.", id, running, r.in.Env, id)
	return r.pruneUpgradeSnapshots(ctx, upgradeSnapshotsKept)
}

// pruneUpgradeSnapshots deletes the available snapshots of upgrades of the database except
// the newest keep. Another snapshot, such as the final one, stays.
func (r *installRun) pruneUpgradeSnapshots(ctx context.Context, keep int) error {
	snapshots, err := r.aws.dbSnapshots(ctx, databaseID(r.in.Env), "manual")
	if err != nil {
		return fmt.Errorf("list the snapshots of the database: %w", err)
	}
	prefix := snapshotPrefix(r.in.Env, upgradeKind)
	upgrades := []rdstypes.DBSnapshot{}
	for _, snapshot := range snapshots {
		if strings.HasPrefix(aws.ToString(snapshot.DBSnapshotIdentifier), prefix) &&
			aws.ToString(snapshot.Status) == "available" {
			upgrades = append(upgrades, snapshot)
		}
	}
	slices.SortFunc(upgrades, func(a, b rdstypes.DBSnapshot) int {
		return aws.ToTime(b.SnapshotCreateTime).Compare(aws.ToTime(a.SnapshotCreateTime))
	})
	for _, snapshot := range upgrades[min(keep, len(upgrades)):] {
		id := aws.ToString(snapshot.DBSnapshotIdentifier)
		if err := r.aws.deleteDBSnapshot(ctx, id); err != nil {
			return fmt.Errorf("delete the older snapshot %s: %w", id, err)
		}
		r.log("Deleted the older snapshot %s of an upgrade.", id)
	}
	return nil
}

// finalSnapshot takes the final snapshot of the database before the removal destroys it,
// unless the person chose none. The record keeps its name, also after the removal. A run
// after a failure waits for the same snapshot, or finds that it exists.
func (r *installRun) finalSnapshot(ctx context.Context) error {
	if r.in.NoFinalSnapshot {
		r.log("You chose no final snapshot: the removal deletes the database with its " +
			"backups.")
		return nil
	}
	if r.record.FinalSnapshot == "" {
		if _, err := r.aws.dbInstance(ctx, databaseID(r.in.Env)); err != nil {
			if apiCode(err) == "DBInstanceNotFound" {
				r.log("The database %s does not exist: there is nothing to keep.",
					databaseID(r.in.Env))
				return nil
			}
			return fmt.Errorf("read the database %s: %w", databaseID(r.in.Env), err)
		}
		r.record.FinalSnapshot = snapshotPrefix(r.in.Env, finalKind) + snapshotTime(time.Now())
		if err := r.save(); err != nil {
			return err
		}
	}
	snapshot, err := r.takeSnapshot(ctx, r.record.FinalSnapshot)
	if err != nil {
		return err
	}
	size := int(aws.ToInt32(snapshot.AllocatedStorage))
	r.log("The final snapshot %s keeps the database until you delete it in RDS. It costs "+
		"at most %.2f USD a month: %d GiB at %.3f USD per GiB-month.", r.record.FinalSnapshot,
		snapshotMonthly(size), size, snapshotMonthly(1))
	return nil
}

// snapshotMonthly is the most that a snapshot of a database of size GiB costs each month.
func snapshotMonthly(size int) float64 {
	hourly, ok := price.AWS.Hourly(price.RDSSnapshotGiB)
	if !ok {
		panic("the price list of " + price.AWS.Region + " has no price for " +
			price.RDSSnapshotGiB)
	}
	return hourly * price.HoursEachMonth * float64(size)
}

// FinalSnapshotPrice is what the removal says of the price of a final snapshot of the
// database: the price of one GiB each month, and the most that a snapshot of the storage
// that the database starts with costs each month.
type FinalSnapshotPrice struct {
	GiBMonthly float64 `json:"gib_monthly_usd"`
	GiB        int     `json:"gib"`
	Monthly    float64 `json:"monthly_usd"`
}

func finalSnapshotPrice() FinalSnapshotPrice {
	return FinalSnapshotPrice{GiBMonthly: snapshotMonthly(1), GiB: databaseStorageGiB,
		Monthly: snapshotMonthly(databaseStorageGiB)}
}

// unprotectDatabase turns off the deletion protection of the database, so that the destroy
// of the home stack can delete it. The person confirmed the removal before it started.
func (r *installRun) unprotectDatabase(ctx context.Context) error {
	id := databaseID(r.in.Env)
	instance, err := r.aws.dbInstance(ctx, id)
	if apiCode(err) == "DBInstanceNotFound" {
		r.log("The database %s does not exist.", id)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the database %s: %w", id, err)
	}
	if !aws.ToBool(instance.DeletionProtection) {
		r.log("The database %s has no deletion protection.", id)
		return nil
	}
	if _, err := r.settledDatabase(ctx, id); err != nil {
		return err
	}
	if err := r.aws.protectDatabase(ctx, id, false); err != nil {
		return fmt.Errorf("turn off the deletion protection of the database %s: %w", id, err)
	}
	unprotected := func(instance rdstypes.DBInstance) bool {
		return aws.ToString(instance.DBInstanceStatus) == dbAvailable &&
			!aws.ToBool(instance.DeletionProtection)
	}
	if _, err := r.waitForDatabase(ctx, id, databaseTries, unprotected); err != nil {
		return err
	}
	r.log("The deletion protection of the database %s is off, as you confirmed the removal.",
		id)
	return nil
}

// protectDatabase turns the deletion protection of a DB instance on or off at once.
func (a AWS) protectDatabase(ctx context.Context, id string, on bool) error {
	client, err := sdkClient(ctx, a, "", newRDS)
	if err != nil {
		return err
	}
	_, err = client.ModifyDBInstance(ctx, &rds.ModifyDBInstanceInput{
		DBInstanceIdentifier: aws.String(id), DeletionProtection: aws.Bool(on),
		ApplyImmediately: aws.Bool(true)})
	return a.sdkFailure(err)
}

// removeUpgradeSnapshots deletes the snapshots of the database from upgrades. The final
// snapshot stays.
func (r *installRun) removeUpgradeSnapshots(ctx context.Context) error {
	if err := r.pruneUpgradeSnapshots(ctx, 0); err != nil {
		return err
	}
	snapshots, err := r.aws.dbSnapshots(ctx, databaseID(r.in.Env), "manual")
	if err != nil {
		return fmt.Errorf("list the snapshots of the database: %w", err)
	}
	left := []string{}
	for _, snapshot := range snapshots {
		id := aws.ToString(snapshot.DBSnapshotIdentifier)
		if strings.HasPrefix(id, snapshotPrefix(r.in.Env, upgradeKind)) {
			left = append(left, id+" ("+aws.ToString(snapshot.Status)+")")
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("the snapshots %s of upgrades are not available yet, so they cannot "+
			"be deleted: run the removal again in a few minutes", strings.Join(left, ", "))
	}
	r.log("No snapshot of an upgrade of the database is left.%s", keptFinal(r.record))
	return nil
}

// keptFinal names the final snapshot that the removal keeps, or says nothing.
func keptFinal(record installRecord) string {
	if record.FinalSnapshot == "" {
		return ""
	}
	return " The final snapshot " + record.FinalSnapshot + " stays."
}

// newestSnapshot returns the newest available snapshot of the database of an environment,
// manual or automatic, or "" without one.
func (a AWS) newestSnapshot(ctx context.Context, env string) (string, error) {
	snapshots, err := a.dbSnapshots(ctx, databaseID(env), "")
	if err != nil {
		return "", fmt.Errorf("list the snapshots of the database: %w", err)
	}
	newest := rdstypes.DBSnapshot{}
	for _, snapshot := range snapshots {
		if aws.ToString(snapshot.Status) == "available" &&
			aws.ToTime(snapshot.SnapshotCreateTime).After(aws.ToTime(newest.SnapshotCreateTime)) {
			newest = snapshot
		}
	}
	return aws.ToString(newest.DBSnapshotIdentifier), nil
}
