package setup

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// drillStage is an environment test-env with a database in a real PostgreSQL that holds an
// audit chain, and an account whose restored databases answer at that PostgreSQL.
type drillStage struct {
	t         *testing.T
	installer *Installer
	account   *awstest.Account
	db        *sql.DB
	password  string
	lines     []string
}

func newDrillStage(t *testing.T) *drillStage {
	t.Helper()
	address := storetest.Database(t)
	db, err := store.Open(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	chain := audit.New(db, nil)
	for index := range 3 {
		if _, err := chain.Append(audit.Event{Type: "test.event", Actor: "test",
			Summary: "event " + strconv.Itoa(index), TS: "2026-12-02T12:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}
	password := drillReader(t, db, parsed)
	root := t.TempDir()
	vars := HomeVars{Env: "test-env", Region: "us-west-2", Network: awstest.FixtureVPC,
		Subnets: []string{"subnet-0a", "subnet-0b"}, ZoneID: "Z0F1C7E1",
		Tags:        map[string]string{"example:owner": "owner@example.com"},
		AccessCIDRs: []string{"10.8.0.0/16"}, RouterGroup: "sg-0f1c7e02"}
	if err := writeVarsOf(filepath.Join(root, "test-env"), vars); err != nil {
		t.Fatal(err)
	}
	account := awstest.Start(t, &awstest.Account{
		VPCs: []awstest.VPC{{ID: awstest.FixtureVPC, CIDR: "10.2.0.0/16",
			CIDRs: []string{"100.64.0.0/16"}}},
		Parameters: map[string]string{"/src/test-env/CLANKER_DATABASE_URL": parsed.String() +
			"&options=-c%20statement_timeout%3D5min"},
		DBSnapshots: []awstest.DBSnapshot{
			{ID: "clanker-test-env-core-final-20261101-120000", Instance: "clanker-test-env-core",
				Type: "manual", Status: "available", Created: "2026-11-01T12:00:00Z", Storage: 20},
			{ID: "rds:clanker-test-env-core-2026-12-02-06-00", Instance: "clanker-test-env-core",
				Type: "automated", Status: "available", Created: "2026-12-02T06:00:00Z", Storage: 20},
		},
		RestoredAddress: parsed.Hostname(), RestoredPort: port})
	s := &drillStage{t: t, account: account, db: db, password: password}
	s.installer = &Installer{Root: root, Version: "dev", Wait: time.Millisecond,
		SDK: NewSDK(&fakeClients{identity: `{"Account":"111122223333",` +
			`"Arn":"arn:aws:sts::111122223333:assumed-role/Operator/fixture"}`})}
	return s
}

// drillReader makes a user of its own for the database of the test, which may read its
// events, as the user of the core may on RDS, and puts it into the address. It returns its
// password, which no output may show.
func drillReader(t *testing.T, db *sql.DB, address *url.URL) string {
	t.Helper()
	name := "drill_" + strings.TrimPrefix(address.Path, "/")
	const password = "drill-password-0x5e"
	for _, statement := range []string{
		"CREATE ROLE " + name + " LOGIN PASSWORD '" + password + "'",
		"GRANT CONNECT ON DATABASE " + strings.TrimPrefix(address.Path, "/") + " TO " + name,
		"GRANT SELECT ON events TO " + name,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DROP OWNED BY " + name)
		_, _ = db.Exec("DROP ROLE " + name)
	})
	address.User = url.UserPassword(name, password)
	return password
}

// writeVarsOf writes home.tfvars into the directory of an environment.
func writeVarsOf(dir string, vars HomeVars) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return WriteHomeVars(filepath.Join(dir, "home.tfvars"), vars)
}

func (s *drillStage) drill(snapshot string) (DrillResult, error) {
	in := InstallInput{Env: "test-env", Profile: "fixture-operator"}
	return s.installer.RestoreDrill(context.Background(), in, snapshot,
		Report{Line: func(text string) { s.lines = append(s.lines, text) }})
}

// removed checks that the drill left no database and no security group.
func (s *drillStage) removed() {
	s.t.Helper()
	if len(s.account.DBInstances) != 0 || len(s.account.SecurityGroups) != 0 {
		s.t.Errorf("the drill left %+v and %+v", s.account.DBInstances, s.account.SecurityGroups)
	}
	if strings.Contains(strings.Join(s.lines, "\n"), s.password) {
		s.t.Error("the output shows the password of the database")
	}
}

func TestTheRestoreDrillRestoresTheNewestSnapshotAndChecksItsAuditChain(t *testing.T) {
	s := newDrillStage(t)
	result, err := s.drill("")
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if result.Snapshot != "rds:clanker-test-env-core-2026-12-02-06-00" || result.Events != 3 ||
		!strings.HasPrefix(result.Database, "clanker-test-env-drill-") || result.HeadHash == "" {
		t.Errorf("result = %+v, want the newest snapshot and a chain of 3 events", result)
	}
	restores := s.account.Calls("rds RestoreDBInstanceFromDBSnapshot")
	if len(restores) != 1 {
		t.Fatalf("restores = %+v", restores)
	}
	params := restores[0].Params
	for name, want := range map[string]string{"DBSubnetGroupName": "clanker-test-env-core",
		"MultiAZ": "false", "PubliclyAccessible": "false", "DeletionProtection": "false",
		"DBInstanceClass": "db.t4g.micro", "DBInstanceIdentifier": result.Database} {
		if got := params.Get(name); got != want {
			t.Errorf("the restore has %s = %q, want %q", name, got, want)
		}
	}
	groups := s.account.Calls("ec2 AuthorizeSecurityGroupIngress")
	if len(groups) != 1 {
		t.Fatalf("rules = %+v", groups)
	}
	ingress := []string{}
	for name, values := range groups[0].Params {
		if strings.HasSuffix(name, ".CidrIp") || strings.HasSuffix(name, ".GroupId") {
			ingress = append(ingress, values[0])
		}
	}
	slices.Sort(ingress)
	if !slices.Equal(ingress, []string{"10.2.0.0/16", "10.8.0.0/16", "100.64.0.0/16",
		"sg-0f1c7e02"}) {
		t.Errorf("the group of the drill admits %q, want the network, the access range and "+
			"the router", ingress)
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "holds an audit chain of 3 events that verifies")
	}) {
		t.Errorf("the log = %q", s.lines)
	}
	s.removed()
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM events`).Scan(&count); err != nil || count != 3 {
		t.Errorf("the database has %d events after the drill, %v; want 3", count, err)
	}
}

// A restore can take longer than the 15 minutes that the installer waits for a change of
// the database: the drill waits up to 60 minutes for it.
func TestTheRestoreDrillWaitsForASlowRestore(t *testing.T) {
	s := newDrillStage(t)
	reads := 0
	s.account.OnCall = func(call awstest.Call) error {
		if call.Operation != "rds DescribeDBInstances" {
			return nil
		}
		for index, instance := range s.account.DBInstances {
			if instance.Status != "creating" && instance.Status != "restoring" {
				continue
			}
			reads++
			s.account.DBInstances[index].Status = "restoring"
			if reads > databaseTries+10 {
				s.account.DBInstances[index].Status = "available"
			}
		}
		return nil
	}
	if _, err := s.drill(""); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if reads < databaseTries {
		t.Errorf("the restore took %d reads, want more than %d", reads, databaseTries)
	}
	s.removed()
}

func TestTheRestoreDrillFindsABrokenAuditChainAndStillRemovesItsDatabase(t *testing.T) {
	s := newDrillStage(t)
	if _, err := s.db.Exec(`UPDATE events SET summary = 'changed' WHERE seq = 2`); err != nil {
		t.Fatal(err)
	}
	_, err := s.drill("clanker-test-env-core-final-20261101-120000")
	if err == nil || !strings.Contains(err.Error(), "the audit chain of the restored database "+
		"breaks at the event 2") {
		t.Errorf("err = %v, want the broken chain", err)
	}
	s.removed()
}

func TestTheRestoreDrillSaysWhenThisMachineDoesNotReachTheDatabase(t *testing.T) {
	s := newDrillStage(t)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := closed.Addr().(*net.TCPAddr).Port
	closed.Close()
	s.account.RestoredAddress, s.account.RestoredPort = "127.0.0.1", port
	_, err = s.drill("")
	if err == nil || !strings.Contains(err.Error(), "this machine does not reach the restored "+
		"database") || !strings.Contains(err.Error(), "a path into the network") {
		t.Errorf("err = %v, want the missing path into the network", err)
	}
	s.removed()
}

func TestTheRestoreDrillNeedsAnAvailableSnapshot(t *testing.T) {
	s := newDrillStage(t)
	_, err := s.drill("clanker-test-env-core-upgrade-unknown")
	if err == nil || !strings.Contains(err.Error(), "is not available") {
		t.Errorf("err = %v, want a snapshot that does not exist", err)
	}
	s.account.DBSnapshots = nil
	_, err = s.drill("")
	if err == nil || !strings.Contains(err.Error(), "has no available snapshot") {
		t.Errorf("err = %v, want no snapshot", err)
	}
	if s.account.Called("rds RestoreDBInstanceFromDBSnapshot") ||
		s.account.Called("ec2 CreateSecurityGroup") {
		t.Error("the drill restored without a snapshot")
	}
}

func TestTheDrillConnectsReadOnlyAtTheRestoredDatabase(t *testing.T) {
	got, err := drillURL("postgres://clanker:pw@db.example.com:5432/clanker?sslmode=require&"+
		"options=-c%20statement_timeout%3D5min", "drill.example.com", 5433)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Host != "drill.example.com:5433" || parsed.Path != "/clanker" ||
		parsed.Query().Get("sslmode") != "require" || parsed.Query().Get("options") !=
		"-c statement_timeout=5min -c default_transaction_read_only=on" {
		t.Errorf("the address of the drill is %s", got)
	}
	if _, err := drillURL("not a url", "h", 1); err == nil {
		t.Error("an address without a user passed")
	}
}

// PostgreSQL refuses each write of a session of the drill.
func TestTheSessionOfTheDrillCannotWrite(t *testing.T) {
	address, err := url.Parse(storetest.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		t.Fatal(err)
	}
	drill, err := drillURL(address.String(), address.Hostname(), int32(port))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", drill)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE drill_write (id int)`)
	if err == nil || !strings.Contains(err.Error(), "read-only transaction") {
		t.Errorf("a write of the drill: %v, want the refusal of a read-only transaction", err)
	}
}
