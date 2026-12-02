package setup

import (
	"context"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

const (
	createSnapshotCall = "rds CreateDBSnapshot"
	deleteSnapshotCall = "rds DeleteDBSnapshot"
	modifyCall         = "rds ModifyDBInstance"
	finalOfTestEnv     = "clanker-test-env-core-final-20261101-120000"
)

// upgradeRun is a run of an upgrade of test-env from v1.0.0 to v1.1.0, with a database
// that runs, the upgrade snapshots before, and a final snapshot of an earlier removal.
func upgradeRun(t *testing.T, before ...string) (*installRun, *awstest.Account, *[]string) {
	t.Helper()
	run, account, lines := databaseRun(t, awstest.DBInstance{ID: "clanker-test-env-core",
		Status: "available", ParameterGroup: ownGroup, ApplyStatus: "in-sync", Storage: 20,
		DeletionProtection: true})
	for index, id := range append(before, finalOfTestEnv) {
		account.DBSnapshots = append(account.DBSnapshots, awstest.DBSnapshot{ID: id,
			Instance: "clanker-test-env-core", Type: "manual", Status: "available",
			Created: "2026-11-0" + string(rune('1'+index)) + "T12:00:00Z", Storage: 20})
	}
	run.record = finishedRecord()
	run.release = "v1.1.0"
	run.vars.Tags = map[string]string{"example:owner": "owner@example.com"}
	return run, account, lines
}

// snapshotIDs returns the identifiers of the snapshots of the account, sorted.
func snapshotIDs(account *awstest.Account) []string {
	ids := []string{}
	for _, snapshot := range account.DBSnapshots {
		ids = append(ids, snapshot.ID)
	}
	slices.Sort(ids)
	return ids
}

var upgradeName = regexp.MustCompile(`^clanker-test-env-core-upgrade-v1-0-0-to-v1-1-0-` +
	`\d{8}-\d{6}$`)

func TestAnUpgradeTakesASnapshotAndKeepsTheNewestThree(t *testing.T) {
	older := []string{"clanker-test-env-core-upgrade-v0-7-0-to-v0-8-0-20261101-120000",
		"clanker-test-env-core-upgrade-v0-8-0-to-v0-9-0-20261102-120000",
		"clanker-test-env-core-upgrade-v0-9-0-to-v1-0-0-20261103-120000"}
	run, account, lines := upgradeRun(t, older...)
	if err := run.snapshotBeforeUpgrade(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := run.record.UpgradeSnapshot
	if !upgradeName.MatchString(id) {
		t.Fatalf("the snapshot is %q, want the two releases and the time", id)
	}
	creates := account.Calls(createSnapshotCall)
	if len(creates) != 1 || creates[0].Params.Get("DBInstanceIdentifier") != "clanker-test-env-core" {
		t.Fatalf("creates = %+v, want one of the database", creates)
	}
	if tags := account.DBSnapshots[len(account.DBSnapshots)-1].Tags; tags["clanker_env"] != "test-env" ||
		tags["example:owner"] != "owner@example.com" {
		t.Errorf("the snapshot has the tags %v, want the required tags and the environment", tags)
	}
	want := []string{older[1], older[2], finalOfTestEnv, id}
	slices.Sort(want)
	if got := snapshotIDs(account); !slices.Equal(got, want) {
		t.Errorf("snapshots = %q, want the newest three of upgrades and the final one", got)
	}
	text := strings.Join(*lines, "\n")
	for _, part := range []string{"Deleted the older snapshot " + older[0],
		"The snapshot " + id + " holds the database as v1.0.0 left it",
		"clanker restore-drill --cloud aws --env test-env --snapshot " + id,
		"\"Restore the database\" in the README of the home stack"} {
		if !strings.Contains(text, part) {
			t.Errorf("the log lacks %q:\n%s", part, text)
		}
	}
	saved, err := readRecord(run.home.record())
	if err != nil || saved.UpgradeSnapshot != id {
		t.Errorf("install.json keeps %q, %v; want the snapshot of the run", saved.UpgradeSnapshot,
			err)
	}
	if err := run.snapshotBeforeUpgrade(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(account.Calls(createSnapshotCall)) != 1 || run.record.UpgradeSnapshot != id {
		t.Errorf("a run again took another snapshot than %s", id)
	}
}

// RDS takes a snapshot only of an available database: the step waits while the database
// backs up.
func TestTheSnapshotWaitsForABusyDatabase(t *testing.T) {
	run, account, _ := upgradeRun(t)
	account.DBInstances[0].Status = "backing-up"
	reads := 0
	account.OnCall = func(call awstest.Call) error {
		if call.Operation == databaseCall {
			reads++
			if reads == 3 {
				account.DBInstances[0].Status = "available"
			}
		}
		return nil
	}
	if err := run.snapshotBeforeUpgrade(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reads < 3 || len(account.Calls(createSnapshotCall)) != 1 {
		t.Errorf("reads %d, creates %d: want the snapshot after the backup", reads,
			len(account.Calls(createSnapshotCall)))
	}
}

func TestARunOfTheReleaseThatRunsTakesNoSnapshot(t *testing.T) {
	run, account, lines := upgradeRun(t)
	run.release = "v1.0.0"
	if err := run.snapshotBeforeUpgrade(context.Background()); err != nil {
		t.Fatal(err)
	}
	if account.Called(createSnapshotCall) || run.record.UpgradeSnapshot != "" {
		t.Error("a run of the release that runs took a snapshot")
	}
	if !strings.Contains(strings.Join(*lines, "\n"), "it takes no snapshot of the database") {
		t.Errorf("the log = %q", *lines)
	}
	run.record = installRecord{Env: "test-env"}
	run.release = "v1.1.0"
	if err := run.snapshotBeforeUpgrade(context.Background()); err != nil ||
		account.Called(createSnapshotCall) {
		t.Errorf("a first installation took a snapshot, %v", err)
	}
}

// The record keeps the snapshot of an upgrade that stopped. Another upgrade takes its own.
func TestAnotherUpgradeTakesANewSnapshot(t *testing.T) {
	run, account, _ := upgradeRun(t)
	run.record.UpgradeSnapshot = "clanker-test-env-core-upgrade-v1-0-0-to-v1-0-9-20261130-120000"
	if err := run.snapshotBeforeUpgrade(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !upgradeName.MatchString(run.record.UpgradeSnapshot) ||
		len(account.Calls(createSnapshotCall)) != 1 {
		t.Errorf("the snapshot is %q", run.record.UpgradeSnapshot)
	}
}

func TestASnapshotThatFailsStopsTheStep(t *testing.T) {
	run, account, _ := upgradeRun(t)
	account.OnCall = func(call awstest.Call) error {
		if call.Operation == "rds DescribeDBSnapshots" {
			for index := range account.DBSnapshots {
				if account.DBSnapshots[index].Status == "creating" {
					account.DBSnapshots[index].Status = "failed"
				}
			}
		}
		return nil
	}
	err := run.snapshotBeforeUpgrade(context.Background())
	if err == nil || !strings.Contains(err.Error(), "as failed") {
		t.Errorf("err = %v, want the failed snapshot", err)
	}
}

func TestTheNameOfASnapshotHoldsOnlyWhatRDSAccepts(t *testing.T) {
	for release, want := range map[string]string{"v0.4.0-93-g15b4430": "v0-4-0-93-g15b4430",
		"v1.0.0-dirty": "v1-0-0-dirty", "dev": "dev", "V2.0.0+build..7": "v2-0-0-build-7"} {
		if got := identifierPart(release); got != want {
			t.Errorf("%s: %q, want %q", release, got, want)
		}
	}
}

func TestTheRemovalTakesAFinalSnapshotWithItsPrice(t *testing.T) {
	run, account, lines := upgradeRun(t)
	run.record.FinalSnapshot = ""
	if err := run.finalSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := run.record.FinalSnapshot
	if !regexp.MustCompile(`^clanker-test-env-core-final-\d{8}-\d{6}$`).MatchString(id) ||
		!slices.Contains(snapshotIDs(account), id) {
		t.Fatalf("the final snapshot is %q, snapshots %q", id, snapshotIDs(account))
	}
	if !slices.Contains(*lines, "The final snapshot "+id+" keeps the database until you "+
		"delete it in RDS. It costs at most 1.90 USD a month: 20 GiB at 0.095 USD per "+
		"GiB-month.") {
		t.Errorf("the log = %q", *lines)
	}
	if err := run.finalSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(account.Calls(createSnapshotCall)) != 1 {
		t.Error("a removal again took a second final snapshot")
	}
}

func TestTheRemovalTakesNoFinalSnapshotWhenThePersonChoseNone(t *testing.T) {
	run, account, lines := upgradeRun(t)
	run.in.NoFinalSnapshot = true
	if err := run.finalSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if account.Called(createSnapshotCall) || run.record.FinalSnapshot != "" {
		t.Error("the removal took a final snapshot that the person did not choose")
	}
	if !strings.Contains(strings.Join(*lines, "\n"), "You chose no final snapshot") {
		t.Errorf("the log = %q", *lines)
	}
	run, account, _ = upgradeRun(t)
	account.DBInstances = nil
	if err := run.finalSnapshot(context.Background()); err != nil ||
		account.Called(createSnapshotCall) {
		t.Errorf("a removal without the database took a snapshot, %v", err)
	}
}

func TestTheRemovalTurnsOffTheDeletionProtection(t *testing.T) {
	run, account, lines := upgradeRun(t)
	if err := run.unprotectDatabase(context.Background()); err != nil {
		t.Fatal(err)
	}
	modifies := account.Calls(modifyCall)
	if len(modifies) != 1 || modifies[0].Params.Get("DeletionProtection") != "false" ||
		modifies[0].Params.Get("ApplyImmediately") != "true" ||
		account.DBInstances[0].DeletionProtection {
		t.Fatalf("modifies = %+v, want the protection off at once", modifies)
	}
	if !slices.Contains(*lines, "The deletion protection of the database "+
		"clanker-test-env-core is off, as you confirmed the removal.") {
		t.Errorf("the log = %q", *lines)
	}
	if err := run.unprotectDatabase(context.Background()); err != nil ||
		len(account.Calls(modifyCall)) != 1 {
		t.Errorf("a second run changed the database again, %v", err)
	}
	account.DBInstances = nil
	if err := run.unprotectDatabase(context.Background()); err != nil {
		t.Errorf("a removal after the destroy: %v", err)
	}
}

func TestTheRemovalDeletesTheSnapshotsOfUpgradesAndKeepsTheFinalOne(t *testing.T) {
	run, account, lines := upgradeRun(t,
		"clanker-test-env-core-upgrade-v0-9-0-to-v1-0-0-20261103-120000",
		"clanker-other-core-upgrade-v0-9-0-to-v1-0-0-20261103-120000")
	run.record.FinalSnapshot = finalOfTestEnv
	if err := run.removeUpgradeSnapshots(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := snapshotIDs(account); !slices.Equal(got, []string{
		"clanker-other-core-upgrade-v0-9-0-to-v1-0-0-20261103-120000", finalOfTestEnv}) {
		t.Errorf("snapshots = %q, want the final one and the one of another database", got)
	}
	if !strings.Contains(strings.Join(*lines, "\n"), "The final snapshot "+finalOfTestEnv+
		" stays.") {
		t.Errorf("the log = %q", *lines)
	}
}

func TestTheProofOfTheRemovalLeavesOutTheFinalSnapshot(t *testing.T) {
	run, account, _ := databaseRun(t, awstest.DBInstance{ID: "clanker-test-env-core"})
	account.Tagged = map[string]map[string]string{
		"arn:aws:rds:us-west-2:111122223333:snapshot:" + finalOfTestEnv:  {"clanker_env": "test-env"},
		"arn:aws:rds:us-west-2:111122223333:snapshot:clanker-test-env-x": {"clanker_env": "test-env"},
	}
	run.record.FinalSnapshot = finalOfTestEnv
	left, err := run.taggedLeft(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []string{"tagged: arn:aws:rds:us-west-2:111122223333:snapshot:" +
		"clanker-test-env-x"}) {
		t.Errorf("left = %q, want the other snapshot only", left)
	}
}

func TestAFinalSnapshotCostsItsSizeAtTheListPrice(t *testing.T) {
	if got := snapshotMonthly(20); math.Abs(got-1.90) > 1e-9 {
		t.Errorf("20 GiB cost %.4f USD a month, want 1.90", got)
	}
	price := finalSnapshotPrice()
	if price.GiB != 20 || math.Abs(price.GiBMonthly-0.095) > 1e-9 ||
		math.Abs(price.Monthly-1.90) > 1e-9 {
		t.Errorf("price = %+v", price)
	}
}
