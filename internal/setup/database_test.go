package setup

import (
	"cmp"
	"context"
	"database/sql"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
	"github.com/statik/site-reliability-clanker/internal/setup/stack"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

const (
	databaseCall = "rds DescribeDBInstances"
	rebootCall   = "rds RebootDBInstance"
	ownGroup     = "clanker-test-env-core-pg18-20261202000000000000000001"
)

// databaseRun is a run of the installer after phase 1, with an account that has the
// database of the environment test-env.
func databaseRun(t *testing.T, database awstest.DBInstance) (*installRun, *awstest.Account,
	*[]string) {
	t.Helper()
	account := awstest.Start(t, &awstest.Account{DBInstances: []awstest.DBInstance{database}})
	lines := []string{}
	run := &installRun{Installer: &Installer{Wait: time.Millisecond},
		in:   InstallInput{Env: "test-env"},
		home: stackHome{dir: t.TempDir()},
		aws: AWS{Profile: "fixture-operator", Region: "us-west-2", Env: "test-env",
			SDK: NewSDK(&fakeClients{})},
		out: &lineWriter{send: func(line string) { lines = append(lines, line) }}}
	return run, account, &lines
}

func TestTheFirstRunAfterTheOwnParameterGroupRestartsTheDatabaseOnce(t *testing.T) {
	run, account, lines := databaseRun(t, awstest.DBInstance{ID: "clanker-test-env-core",
		Status: "available", ParameterGroup: ownGroup, ApplyStatus: "pending-reboot"})
	if err := run.applyDatabaseParameters(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(*lines, "\n"))
	}
	if reboots := account.Calls(rebootCall); len(reboots) != 1 ||
		reboots[0].Params.Get("DBInstanceIdentifier") != "clanker-test-env-core" {
		t.Fatalf("reboots = %+v, want one of clanker-test-env-core", reboots)
	}
	text := strings.Join(*lines, "\n")
	for _, want := range []string{"applies the parameter group " + ownGroup + " of the " +
		"database clanker-test-env-core only at a restart", "phase 2 starts the new one",
		"available again, with its parameter group " + ownGroup + " in sync"} {
		if !strings.Contains(text, want) {
			t.Errorf("the log lacks %q:\n%s", want, text)
		}
	}
	code, err := databaseCode()
	if err != nil || run.record.DatabaseCode != code {
		t.Errorf("the record has the settings %q of the database, want %q (%v)",
			run.record.DatabaseCode, code, err)
	}
	saved, err := readRecord(run.home.record())
	if err != nil || saved.DatabaseCode != code {
		t.Errorf("install.json has %q, %v; want the code of the settings", saved.DatabaseCode,
			err)
	}
	if err := run.applyDatabaseParameters(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reboots := account.Calls(rebootCall); len(reboots) != 1 {
		t.Errorf("a second run restarted the database again: %d restarts", len(reboots))
	}
}

func TestADatabaseInSyncIsNotRestarted(t *testing.T) {
	run, account, lines := databaseRun(t, awstest.DBInstance{ID: "clanker-test-env-core",
		Status: "available", ParameterGroup: ownGroup, ApplyStatus: "in-sync"})
	if err := run.applyDatabaseParameters(context.Background()); err != nil {
		t.Fatal(err)
	}
	if account.Called(rebootCall) {
		t.Error("the step restarted a database whose parameter group is in sync")
	}
	if !slices.Contains(*lines, "The database clanker-test-env-core uses its parameter "+
		"group "+ownGroup+", which is in-sync.") {
		t.Errorf("the log = %q", *lines)
	}
}

// After phase 1 a change of the class can still run: the step waits until the database is
// available before it decides.
func TestTheStepWaitsForADatabaseThatChanges(t *testing.T) {
	run, account, _ := databaseRun(t, awstest.DBInstance{ID: "clanker-test-env-core",
		Status: "backing-up", ParameterGroup: ownGroup, ApplyStatus: "applying"})
	reads := 0
	account.OnCall = func(call awstest.Call) error {
		if call.Operation == databaseCall {
			reads++
			if reads == 3 {
				account.DBInstances[0].Status = "available"
				account.DBInstances[0].ApplyStatus = "pending-reboot"
			}
		}
		return nil
	}
	if err := run.applyDatabaseParameters(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := account.Calls(databaseCall, rebootCall)
	if len(calls) < 4 || calls[2].Operation != databaseCall || calls[3].Operation != rebootCall {
		t.Errorf("the calls = %+v, want the restart after the database is available", calls)
	}
}

func TestAMissingDatabaseFailsTheStep(t *testing.T) {
	run, _, _ := databaseRun(t, awstest.DBInstance{ID: "clanker-other-core",
		Status: "available", ParameterGroup: ownGroup, ApplyStatus: "in-sync"})
	err := run.applyDatabaseParameters(context.Background())
	if err == nil || !strings.Contains(err.Error(), "read the database clanker-test-env-core") ||
		!strings.Contains(err.Error(), "DBInstanceNotFound") {
		t.Errorf("err = %v, want the database that RDS does not find", err)
	}
	if run.record.DatabaseCode != "" {
		t.Error("a failed step recorded the settings of the database")
	}
}

func TestADatabaseThatStaysOutOfSyncFailsTheStep(t *testing.T) {
	run, account, _ := databaseRun(t, awstest.DBInstance{ID: "clanker-test-env-core",
		Status: "available", ParameterGroup: ownGroup, ApplyStatus: "pending-reboot"})
	account.OnCall = func(call awstest.Call) error {
		if call.Operation == databaseCall && account.DBInstances[0].Status == "rebooting" {
			account.DBInstances[0].Status = "available"
			account.DBInstances[0].ApplyStatus = "pending-reboot"
		}
		return nil
	}
	err := run.applyDatabaseParameters(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the database clanker-test-env-core is "+
		"still available, with its parameter group "+ownGroup+" pending-reboot, after 15 "+
		"minutes") {
		t.Errorf("err = %v, want a group that is not in sync after the restart", err)
	}
	if reboots := account.Calls(rebootCall); len(reboots) != 1 {
		t.Errorf("the step restarted the database %d times, want once", len(reboots))
	}
	if run.record.DatabaseCode != "" {
		t.Error("a failed step recorded the settings of the database")
	}
}

// RDS can answer the first reads after the call of the restart with the state from before
// it: the step waits for the group in sync and restarts nothing more.
func TestTheStepWaitsUntilTheRestartShows(t *testing.T) {
	run, account, _ := databaseRun(t, awstest.DBInstance{ID: "clanker-test-env-core",
		Status: "available", ParameterGroup: ownGroup, ApplyStatus: "pending-reboot"})
	restarted, reads := false, 0
	account.OnCall = func(call awstest.Call) error {
		switch {
		case call.Operation == rebootCall:
			restarted = true
		case call.Operation != databaseCall || !restarted:
		case reads < 2:
			reads++
			account.DBInstances[0].Status = "available"
			account.DBInstances[0].ApplyStatus = "pending-reboot"
		case reads == 2:
			reads++
			account.DBInstances[0].Status = "rebooting"
		}
		return nil
	}
	if err := run.applyDatabaseParameters(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := account.Calls(databaseCall, rebootCall)
	if reboots := account.Calls(rebootCall); len(reboots) != 1 || reads != 3 ||
		calls[len(calls)-1].Operation != databaseCall {
		t.Errorf("restarts %d, late reads %d, calls %+v: want one restart and a wait", len(reboots),
			reads, calls)
	}
	if run.record.DatabaseCode == "" {
		t.Error("the step did not record the settings of the database")
	}
}

// databaseLocal reads a local value of database.tf of the home stack.
func databaseLocal(t *testing.T, name string) string {
	t.Helper()
	files, err := stack.AWS()
	if err != nil {
		t.Fatal(err)
	}
	text, err := fs.ReadFile(files, databaseFile)
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*"?([^"\n]+)"?\s*$`).FindSubmatch(text)
	if match == nil {
		t.Fatalf("database.tf has no local value %s", name)
	}
	return string(match[1])
}

func TestTheWizardKnowsTheStorageOfTheDatabase(t *testing.T) {
	if got := databaseLocal(t, "database_storage_gib"); got != strconv.Itoa(databaseStorageGiB) {
		t.Errorf("database.tf starts the storage at %s GiB, the wizard at %d", got,
			databaseStorageGiB)
	}
	if got := databaseLocal(t, "database_storage_limit_gib"); got !=
		strconv.Itoa(databaseStorageLimitGiB) {
		t.Errorf("database.tf grows the storage up to %s GiB, the wizard to %d", got,
			databaseStorageLimitGiB)
	}
}

// The core gives CLANKER_DATABASE_URL to pgx, which sends the option to PostgreSQL when
// it connects: each connection of the core stops a statement after the time of the stack.
// statementOption returns the option of the statement timeout that database.tf puts into
// the URL of the core, with its value.
func statementOption(t *testing.T) string {
	t.Helper()
	files, err := stack.AWS()
	if err != nil {
		t.Fatal(err)
	}
	text, err := fs.ReadFile(files, databaseFile)
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`"(options=[^"$]*)\$\{local\.database_statement_timeout\}"`).
		FindSubmatch(text)
	if match == nil {
		t.Fatal("database.tf puts no statement timeout into the URL of the core")
	}
	return string(match[1]) + databaseLocal(t, "database_statement_timeout")
}

func TestTheDatabaseURLLimitsEachStatementOfTheCore(t *testing.T) {
	url := "postgres://clanker:password@clanker-test-core.example.com:5432/clanker?" +
		"sslmode=require&" + statementOption(t)
	config, err := pgconn.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.RuntimeParams["options"]; got != "-c statement_timeout=5min" {
		t.Errorf("pgx sends the options %q, want -c statement_timeout=5min", got)
	}
	if config.TLSConfig == nil || config.Database != "clanker" {
		t.Errorf("the URL lost TLS or the database: %+v", config)
	}
}

// PostgreSQL accepts the option when the core connects, and the session then has the
// statement timeout.
func TestPostgreSQLTakesTheStatementTimeoutOfTheURL(t *testing.T) {
	db, err := sql.Open("pgx", storetest.Database(t)+"&"+statementOption(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var timeout string
	if err := db.QueryRow(`SHOW statement_timeout`).Scan(&timeout); err != nil {
		t.Fatalf("connect with the option of the URL: %v", err)
	}
	if timeout != "5min" {
		t.Errorf("the session has statement_timeout %q, want 5min", timeout)
	}
}

func TestTheWizardOffersTwoClassesWithTheirPrices(t *testing.T) {
	classes := DatabaseClasses()
	want := []DatabaseClass{{Class: "db.t4g.micro", Purpose: PurposeTest, Hourly: 0.016},
		{Class: "db.t4g.small", Purpose: PurposeProduction, Hourly: 0.032}}
	if len(classes) != len(want) {
		t.Fatalf("classes = %+v", classes)
	}
	for index, class := range classes {
		if class.Class != want[index].Class || class.Purpose != want[index].Purpose ||
			class.Hourly != want[index].Hourly ||
			math.Abs(class.Weekly-want[index].Hourly*168) > 1e-9 {
			t.Errorf("class %d = %+v, want %+v", index, class, want[index])
		}
		if err := CheckDatabaseClass(class.Class); err != nil {
			t.Error(err)
		}
	}
	for _, other := range []string{"", "db.r7g.large", "db.t4g.micro "} {
		if err := CheckDatabaseClass(other); err == nil {
			t.Errorf("the class %q passed", other)
		}
	}
	storage := databaseStorage()
	if storage.GiB != 20 || storage.LimitGiB != 100 || math.Abs(storage.Monthly-2.30) > 0.005 ||
		math.Abs(storage.LimitMonthly-11.50) > 0.005 {
		t.Errorf("storage = %+v, want 20 GiB for 2.30 USD a month, at most 100 GiB for 11.50",
			storage)
	}
}

func TestThePriceOfOneWeekFollowsTheClassOfTheDatabase(t *testing.T) {
	test, production := weeklyPrice(HomeVars{}), weeklyPrice(HomeVars{DatabaseClass: "db.t4g.small"})
	if math.Abs(production-test-0.016*168) > 1e-9 {
		t.Errorf("production costs %.4f a week and test %.4f, want 2.69 more", production, test)
	}
	lines := homeStackPrices(databaseShape{class: "db.t4g.small"})
	if lines[1].Size != "db.t4g.small" || lines[2].Size != "20 GiB gp3" ||
		math.Abs(lines[2].Weekly-0.115*20/730*168) > 1e-9 {
		t.Errorf("lines = %+v, want the class and 20 GiB of storage", lines)
	}
}

func TestThePlanNamesTheClassAndTheGrowthOfTheDatabase(t *testing.T) {
	for class, want := range map[string]string{"": "db.t4g.micro, the class for a test " +
		"environment", "db.t4g.small": "db.t4g.small, the class for production"} {
		plan := awsPlan(State{Target: TargetAWS, Env: "prod-1", PlaceMode: PlaceExisting,
			Network: "vpc-1", DatabaseClass: class}, "")
		text := details(plan)
		for _, part := range []string{want, "20 GiB of gp3 storage, which RDS grows by itself " +
			"up to 100 GiB: 2.30 USD a month now, at most 11.50 USD a month",
			"the storage of the database above 20 GiB, as it grows"} {
			if !strings.Contains(text, part) {
				t.Errorf("class %q: the plan lacks %q: %s", class, part, text)
			}
		}
		if plan.Prices.Lines[1].Size != cmp.Or(class, DefaultDatabaseClass) {
			t.Errorf("class %q: the price line of the database is %+v", class,
				plan.Prices.Lines[1])
		}
	}
}

func TestTheDaysOfBackupsSurviveAWriteAndKeepTheirDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	vars := HomeVars{Env: "e", Region: "r", Network: "vpc-1", Subnets: []string{"a", "b"},
		ZoneID: "z", Tags: map[string]string{}, BackupDays: 21}
	if err := WriteHomeVars(path, vars); err != nil {
		t.Fatal(err)
	}
	read, _, err := ReadHomeVars(path)
	if err != nil || read.BackupDays != 21 {
		t.Errorf("read %d, %v; want 21", read.BackupDays, err)
	}
	for _, text := range []string{"database_backup_days = 6\n", "database_backup_days = 36\n",
		"database_backup_days = \"week\"\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadHomeVars(path); err == nil ||
			!strings.Contains(err.Error(), "from 7 to 35") {
			t.Errorf("%q: %v, want a refusal", text, err)
		}
	}
	for _, c := range []struct{ in, saved, want int }{{0, 0, 7}, {0, 14, 14}, {35, 14, 35}} {
		merged := merge(InstallInput{Env: "e", BackupDays: c.in}, HomeVars{BackupDays: c.saved})
		if merged.BackupDays != c.want {
			t.Errorf("input %d, saved %d: %d, want %d", c.in, c.saved, merged.BackupDays, c.want)
		}
	}
	for days, ok := range map[int]bool{6: false, 7: true, 35: true, 36: false} {
		if err := CheckBackupDays(days); (err == nil) != ok {
			t.Errorf("%d days: %v", days, err)
		}
	}
}

func TestTheClassOfTheDatabaseSurvivesAWriteAndKeepsItsDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	vars := HomeVars{Env: "e", Region: "r", Network: "vpc-1", Subnets: []string{"a", "b"},
		ZoneID: "z", Tags: map[string]string{}, DatabaseClass: "db.t4g.small"}
	if err := WriteHomeVars(path, vars); err != nil {
		t.Fatal(err)
	}
	read, _, err := ReadHomeVars(path)
	if err != nil || read.DatabaseClass != "db.t4g.small" {
		t.Errorf("read %q, %v", read.DatabaseClass, err)
	}
	cases := []struct{ in, saved, want string }{
		{"", "", DefaultDatabaseClass}, {"", "db.t4g.small", "db.t4g.small"},
		{"db.t4g.micro", "db.t4g.small", "db.t4g.micro"}}
	for _, c := range cases {
		merged := merge(InstallInput{Env: "e", DatabaseClass: c.in},
			HomeVars{DatabaseClass: c.saved})
		if merged.DatabaseClass != c.want {
			t.Errorf("input %q, saved %q: %q, want %q", c.in, c.saved, merged.DatabaseClass,
				c.want)
		}
	}
	text, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(text), "\ndatabase_instance_class = "+
		"\"db.t4g.small\"\n") {
		t.Errorf("home.tfvars = %s, %v", text, err)
	}
}

// The review of the first run after the database got its own settings: the record of an
// installation from before has no settings of the database, and home.tfvars no class.
func TestTheReviewSaysWhenTheSettingsOfTheDatabaseChange(t *testing.T) {
	plan := awsPlan(State{Target: TargetAWS, Env: "test-env", PlaceMode: PlaceExisting,
		Network: "vpc-1", ZoneID: "ZEXAMPLE", ZoneName: "example.com", Source: "/src",
		KeyChoice: ModelHosted}, "")
	unrecorded := finishedRecord()
	unrecorded.DatabaseCode = ""
	production := savedInputs()
	production.DatabaseClass = "db.t4g.small"
	longer := savedInputs()
	longer.BackupDays = 14
	cases := []struct {
		name   string
		record installRecord
		code   string
		chosen HomeVars
		want   []string
	}{
		{"a record without the settings of the database", unrecorded, recordedDatabase,
			savedInputs(), []string{"Change: " + firstDatabaseSettings(7)}},
		{"other settings of the database", finishedRecord(), strings.Repeat("d1", 32),
			savedInputs(), []string{"Change: The settings of the database, from the code of " +
				"v1.0.0. A new value of a parameter applies without a restart; the database " +
				"restarts before phase 2 only when RDS asks for it."}},
		{"the class of production", finishedRecord(), recordedDatabase, production,
			[]string{"Change: The class of the database: db.t4g.small (the last run: " +
				"db.t4g.micro). RDS changes it in place in phase 1: the database and the " +
				"dashboard are away for a few minutes."}},
		{"longer backups", finishedRecord(), recordedDatabase, longer,
			[]string{"Change: The days of the automatic backups of the database: 14 (the last " +
				"run: 7). RDS changes them online."}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			facts := runFacts{record: c.record, release: "v1.0.0", nanos: DefaultNanos,
				appBuild: true, saved: savedInputs(), chosen: c.chosen,
				bootstrapCode: recordedCode, settings: digestsOf(c.chosen, c.record.Outputs),
				databaseCode: c.code}
			got := reviewLines(awsReview(plan, facts))
			want := append(c.want, keptParts(plan, partDatabase)...)
			if !slices.Equal(got, want) {
				t.Errorf("review =\n%s\nwant\n%s", strings.Join(got, "\n"),
					strings.Join(want, "\n"))
			}
		})
	}
}
