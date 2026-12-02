package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/statik/site-reliability-clanker/internal/price"
	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

// The purposes of an environment, which choose the class of its database.
const (
	PurposeTest       = "test"
	PurposeProduction = "production"
)

// DefaultDatabaseClass is the class of the database of an environment that does not
// choose one: the class of a test environment, which every database had before the choice.
const DefaultDatabaseClass = "db.t4g.micro"

// DefaultBackupDays is the number of days of the automatic backups of a database that
// does not choose: a week.
const DefaultBackupDays = 7

// CheckBackupDays refuses a number of days of backups that RDS and the home stack do not
// accept: 7 to 35.
func CheckBackupDays(days int) error {
	if days < DefaultBackupDays || days > 35 {
		return fmt.Errorf("%d days of backups are not possible: choose 7 to 35", days)
	}
	return nil
}

// checkDatabaseChoice checks the class and the days of backups of the database that the
// wizard posts. An empty class and zero days keep those of home.tfvars.
func checkDatabaseChoice(class string, days int) error {
	if class != "" {
		if err := CheckDatabaseClass(class); err != nil {
			return err
		}
	}
	if days != 0 {
		return CheckBackupDays(days)
	}
	return nil
}

// The storage of the database in database.tf of the home stack: RDS grows it from its size
// up to its limit. TestTheWizardKnowsTheStorageOfTheDatabase keeps them equal.
const (
	databaseStorageGiB      = 20
	databaseStorageLimitGiB = 100
)

// databaseShape is what the person chose of the database: its class, the days of its
// backups and a standby in a second zone. Empty values are the defaults.
type databaseShape struct {
	class   string
	days    int
	multiAZ bool
}

// shapeOf returns the database of the inputs of home.tfvars.
func shapeOf(vars HomeVars) databaseShape {
	return databaseShape{class: vars.DatabaseClass, days: vars.BackupDays, multiAZ: vars.MultiAZ}
}

// databaseShape returns the database that the wizard chose. No choice of a standby is one
// zone.
func (state State) databaseShape() databaseShape {
	return databaseShape{class: state.DatabaseClass, days: state.BackupDays,
		multiAZ: state.MultiAZ != nil && *state.MultiAZ}
}

// DatabaseClass is a class of the database that the wizard offers, with the purpose of the
// environment that it fits and its price.
type DatabaseClass struct {
	Class   string  `json:"class"`
	Purpose string  `json:"purpose"`
	Hourly  float64 `json:"hourly_usd"`
	Weekly  float64 `json:"weekly_usd"`
	// MultiAZExtraWeekly is what a standby in a second zone adds each week: the second
	// instance and the second copy of the storage.
	MultiAZExtraWeekly float64 `json:"multi_az_extra_weekly_usd"`
}

// databasePurposes are the classes of the database that the home stack accepts, by the
// purpose of the environment.
var databasePurposes = []DatabaseClass{
	{Class: "db.t4g.micro", Purpose: PurposeTest},
	{Class: "db.t4g.small", Purpose: PurposeProduction},
}

// DatabaseClasses returns the classes of the database with their prices. A class without a
// price is an error in this program, and it stops the program.
func DatabaseClasses() []DatabaseClass {
	classes := []DatabaseClass{}
	storage := (listed(price.RDSStorageMultiAZGiB) - listed(price.RDSStorageGiB)) *
		databaseStorageGiB
	for _, class := range databasePurposes {
		hourly := listed(class.Class)
		class.Hourly, class.Weekly = hourly, hourly*price.HoursEachWeek
		class.MultiAZExtraWeekly = (listed(class.Class+price.MultiAZ) - hourly + storage) *
			price.HoursEachWeek
		classes = append(classes, class)
	}
	return classes
}

// listed returns the price of a size for each hour. A size without a price is an error in
// this program, and it stops the program.
func listed(size string) float64 {
	hourly, ok := price.AWS.Hourly(size)
	if !ok {
		panic("the price list of " + price.AWS.Region + " has no price for " + size)
	}
	return hourly
}

// CheckDatabaseClass refuses a class that the home stack does not accept.
func CheckDatabaseClass(class string) error {
	if slices.ContainsFunc(databasePurposes, func(known DatabaseClass) bool {
		return known.Class == class
	}) {
		return nil
	}
	return fmt.Errorf("the database class %q is not offered: choose db.t4g.micro for a "+
		"test environment or db.t4g.small for production", class)
}

// DatabaseStorage is the storage of the database and its price for each month: its size
// now and its limit.
type DatabaseStorage struct {
	GiB          int     `json:"gib"`
	LimitGiB     int     `json:"limit_gib"`
	Monthly      float64 `json:"monthly_usd"`
	LimitMonthly float64 `json:"limit_monthly_usd"`
}

// databaseStorage returns the storage of the database with its prices.
func databaseStorage() DatabaseStorage {
	hourly, ok := price.AWS.Hourly(price.RDSStorageGiB)
	if !ok {
		panic("the price list of " + price.AWS.Region + " has no price for " +
			price.RDSStorageGiB)
	}
	monthly := hourly * price.HoursEachMonth
	return DatabaseStorage{GiB: databaseStorageGiB, LimitGiB: databaseStorageLimitGiB,
		Monthly: monthly * databaseStorageGiB, LimitMonthly: monthly * databaseStorageLimitGiB}
}

// storageText says how the storage of the database grows, with its price.
func storageText() string {
	storage := databaseStorage()
	return fmt.Sprintf("%d GiB of gp3 storage, which RDS grows by itself up to %d GiB: "+
		"%.2f USD a month now, at most %.2f USD a month", storage.GiB, storage.LimitGiB,
		storage.Monthly, storage.LimitMonthly)
}

// databaseFile is the file of the home stack that holds the settings of the database.
const databaseFile = "database.tf"

// databaseCode returns the SHA-256 of the settings of the database in the home stack that
// this binary applies. The record keeps it, so that the review of the next run says when
// they change.
func databaseCode() (string, error) {
	files, err := stack.AWS()
	if err != nil {
		return "", fmt.Errorf("open the files of the home stack: %w", err)
	}
	content, err := fs.ReadFile(files, databaseFile)
	if err != nil {
		return "", fmt.Errorf("read the settings of the database: %w", err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), nil
}

// databaseID returns the identifier of the database of the core of an environment.
func databaseID(env string) string { return "clanker-" + env + "-core" }

// The states of RDS that the installer reads: of an instance, and of the parameter group
// of an instance.
const (
	dbAvailable     = "available"
	groupInSync     = "in-sync"
	groupApplying   = "applying"
	groupNeedsStart = "pending-reboot"
)

// databaseTries is how many times the installer reads the database while it waits for it:
// 15 minutes at the usual pause of 10 seconds. A restore from a snapshot can take longer:
// restoreTries is 60 minutes.
const (
	databaseTries = 90
	restoreTries  = 360
)

// dbInstance reads a DB instance of RDS.
func (a AWS) dbInstance(ctx context.Context, id string) (rdstypes.DBInstance, error) {
	client, err := sdkClient(ctx, a, "", newRDS)
	if err != nil {
		return rdstypes.DBInstance{}, err
	}
	answer, err := client.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{
		DBInstanceIdentifier: aws.String(id)})
	if err != nil {
		return rdstypes.DBInstance{}, a.sdkFailure(err)
	}
	if len(answer.DBInstances) != 1 {
		return rdstypes.DBInstance{}, fmt.Errorf("RDS gave %d instances for the identifier "+
			"%s", len(answer.DBInstances), id)
	}
	return answer.DBInstances[0], nil
}

// rebootDB restarts a DB instance of RDS, in its zone.
func (a AWS) rebootDB(ctx context.Context, id string) error {
	client, err := sdkClient(ctx, a, "", newRDS)
	if err != nil {
		return err
	}
	_, err = client.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{
		DBInstanceIdentifier: aws.String(id)})
	return a.sdkFailure(err)
}

// parameterGroup returns the name of the parameter group of an instance and how far RDS
// applied it.
func parameterGroup(instance rdstypes.DBInstance) (string, string) {
	if len(instance.DBParameterGroups) == 0 {
		return "", ""
	}
	group := instance.DBParameterGroups[0]
	return aws.ToString(group.DBParameterGroupName), aws.ToString(group.ParameterApplyStatus)
}

// applyDatabaseParameters restarts the database once when RDS holds its parameter group
// for a restart. RDS reads a parameter group that is new to an instance only at a restart,
// so the first run after the stack gave the database its own group restarts it here,
// before phase 2 replaces the core anyway. The core that runs loses its database for that
// time, and the auto scaling group can replace it when its health check fails; phase 2
// starts the new one. Each later run finds the group in sync and does nothing. Then the
// record keeps the SHA-256 of the settings of the database that phase 1 applied.
func (r *installRun) applyDatabaseParameters(ctx context.Context) error {
	code, err := databaseCode()
	if err != nil {
		return err
	}
	if err := r.restartForParameters(ctx, databaseID(r.in.Env)); err != nil {
		return err
	}
	r.record.DatabaseCode = code
	return r.save()
}

// restartForParameters restarts the database when RDS reports its parameter group as
// waiting for a restart, and checks that the group is in sync after it.
func (r *installRun) restartForParameters(ctx context.Context, id string) error {
	instance, err := r.settledDatabase(ctx, id)
	if err != nil {
		return err
	}
	group, status := parameterGroup(instance)
	if status != groupNeedsStart {
		r.log("The database %s uses its parameter group %s, which is %s.", id, group, status)
		return nil
	}
	r.log("RDS applies the parameter group %s of the database %s only at a restart. The "+
		"database restarts now, for about a minute. The control plane that runs loses its "+
		"database for that time, and the auto scaling group can replace it; phase 2 starts "+
		"the new one.", group, id)
	if err := r.aws.rebootDB(ctx, id); err != nil {
		return fmt.Errorf("restart the database %s: %w", id, err)
	}
	// RDS can report the database available with the old state for a while after the call.
	if _, err := r.waitForDatabase(ctx, id, databaseTries, inSync); err != nil {
		return err
	}
	r.log("The database %s is available again, with its parameter group %s in sync.", id,
		group)
	return nil
}

// settledDatabase waits until the database is available and RDS no longer applies its
// parameter group, and returns it.
func (r *installRun) settledDatabase(ctx context.Context, id string) (rdstypes.DBInstance,
	error) {
	return r.waitForDatabase(ctx, id, databaseTries, settled)
}

// settled reports whether the database is available and RDS no longer applies its
// parameter group.
func settled(instance rdstypes.DBInstance) bool {
	_, status := parameterGroup(instance)
	return aws.ToString(instance.DBInstanceStatus) == dbAvailable && status != groupApplying
}

// inSync reports whether the database is available with its parameter group in sync.
func inSync(instance rdstypes.DBInstance) bool {
	_, status := parameterGroup(instance)
	return aws.ToString(instance.DBInstanceStatus) == dbAvailable && status == groupInSync
}

// waitForDatabase reads the database until done reports true, at most tries times at the
// usual pause of 10 seconds, and returns the last read.
func (r *installRun) waitForDatabase(ctx context.Context, id string, tries int,
	done func(rdstypes.DBInstance) bool) (rdstypes.DBInstance, error) {
	var instance rdstypes.DBInstance
	finished, err := r.poll(ctx, tries, func() (bool, error) {
		var err error
		instance, err = r.aws.dbInstance(ctx, id)
		if err != nil {
			return false, fmt.Errorf("read the database %s: %w", id, err)
		}
		return done(instance), nil
	})
	if err != nil || finished {
		return instance, err
	}
	group, status := parameterGroup(instance)
	return instance, fmt.Errorf("the database %s is still %s, with its parameter group %s %s, "+
		"after %d minutes. Look at it in RDS, and run again when RDS reports it available",
		id, aws.ToString(instance.DBInstanceStatus), group, status, tries/6)
}
