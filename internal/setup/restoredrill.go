package setup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver

	"github.com/statik/site-reliability-clanker/internal/audit"
)

// DrillSteps are the steps of the restore drill, in order. The removal of the restored
// database runs after them, also when one of them failed.
var DrillSteps = []string{
	"Check this machine and the AWS session",
	"Choose the snapshot",
	"Restore the snapshot into a new database",
	"Check the audit chain of the restored database",
}

// DrillResult is what the restore drill proved: the snapshot that it restored, and the
// check of the audit chain in the restored database.
type DrillResult struct {
	Snapshot string `json:"snapshot"`
	Database string `json:"database"`
	Events   int    `json:"events"`
	HeadHash string `json:"head_hash"`
}

// restoreDrill is one run of the restore drill: the database that it restores and the
// security group that lets this machine reach it.
type restoreDrill struct {
	*installRun
	snapshot string
	database string
	group    string
	address  string
	port     int32
	result   DrillResult
}

// RestoreDrill restores a snapshot of the database of an environment into a new database
// next to the one that runs, connects to it read-only from this machine and checks its
// audit chain, and then removes it. Without a snapshot it restores the newest available
// one, manual or automatic. The database that runs and the control plane are not touched.
func (i *Installer) RestoreDrill(ctx context.Context, in InstallInput, snapshot string,
	report Report) (DrillResult, error) {
	r, err := i.begin(in, &report)
	if err != nil {
		return DrillResult{}, err
	}
	d := &restoreDrill{installRun: r, snapshot: snapshot}
	err = r.steps(ctx, report, DrillSteps, []func(context.Context) error{d.check,
		d.choose, d.restore, d.verify})
	// The removal runs also after an interrupt, with its own time.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), drillCleanupTime)
	defer cancel()
	err = errors.Join(err, r.redact.err(d.remove(cleanup)))
	r.out.Flush()
	return d.result, err
}

// drillCleanupTime is how long the removal of the restored database may take: a restore
// that still runs, and then the deletion, each up to 60 minutes.
const drillCleanupTime = 2*time.Hour + 10*time.Minute

// check checks the session and the inputs of the environment.
func (d *restoreDrill) check(ctx context.Context) error {
	if err := d.session(ctx); err != nil {
		return err
	}
	if !networkIDPattern.MatchString(d.vars.Network) {
		return fmt.Errorf("the environment %s has no network in %s: run the drill on the "+
			"machine that installed it", d.in.Env, d.home.vars())
	}
	return nil
}

// choose takes the snapshot that the person named, or the newest available one.
func (d *restoreDrill) choose(ctx context.Context) error {
	if d.snapshot == "" {
		newest, err := d.aws.newestSnapshot(ctx, d.in.Env)
		if err != nil {
			return err
		}
		if newest == "" {
			return fmt.Errorf("the database %s has no available snapshot to restore",
				databaseID(d.in.Env))
		}
		d.snapshot = newest
	}
	snapshot, found, err := d.aws.dbSnapshot(ctx, d.snapshot)
	if err != nil {
		return fmt.Errorf("read the snapshot %s: %w", d.snapshot, err)
	}
	if !found || aws.ToString(snapshot.Status) != "available" {
		return fmt.Errorf("the snapshot %s is not available: name an available snapshot of "+
			"%s, or none for the newest", d.snapshot, databaseID(d.in.Env))
	}
	d.result.Snapshot = d.snapshot
	d.log("The drill restores the snapshot %s of %s, taken %s.", d.snapshot,
		aws.ToString(snapshot.DBInstanceIdentifier),
		aws.ToTime(snapshot.SnapshotCreateTime).UTC().Format(time.RFC3339))
	return nil
}

// restore makes a security group that admits what the load balancer admits on the port of
// the database, and restores the snapshot into a new private database in one zone, without
// deletion protection, in the subnets of the database that runs.
func (d *restoreDrill) restore(ctx context.Context) error {
	stamp := snapshotTime(time.Now())
	group, err := d.drillGroup(ctx, "clanker-"+d.in.Env+"-drill-"+stamp)
	if err != nil {
		return err
	}
	d.group = group
	d.database = "clanker-" + d.in.Env + "-drill-" + stamp
	client, err := sdkClient(ctx, d.aws, "", newRDS)
	if err != nil {
		return err
	}
	_, err = client.RestoreDBInstanceFromDBSnapshot(ctx,
		&rds.RestoreDBInstanceFromDBSnapshotInput{DBInstanceIdentifier: aws.String(d.database),
			DBSnapshotIdentifier: aws.String(d.snapshot),
			DBInstanceClass:      aws.String(DefaultDatabaseClass),
			DBSubnetGroupName:    aws.String(databaseID(d.in.Env)),
			VpcSecurityGroupIds:  []string{group}, MultiAZ: aws.Bool(false),
			PubliclyAccessible: aws.Bool(false), DeletionProtection: aws.Bool(false),
			Tags: rdsTags(d.snapshotTags())})
	if err != nil {
		d.database = ""
		return fmt.Errorf("restore the snapshot %s: %w", d.snapshot, d.aws.sdkFailure(err))
	}
	d.result.Database = d.database
	d.log("RDS restores the snapshot into the new database %s. This takes 10 to 30 minutes.",
		d.database)
	instance, err := d.waitForDatabase(ctx, d.database, restoreTries,
		func(instance rdstypes.DBInstance) bool {
			return aws.ToString(instance.DBInstanceStatus) == dbAvailable
		})
	if err != nil {
		return err
	}
	if instance.Endpoint == nil {
		return fmt.Errorf("RDS gave the database %s no address", d.database)
	}
	d.address, d.port = aws.ToString(instance.Endpoint.Address), aws.ToInt32(instance.Endpoint.Port)
	d.log("The restored database %s answers at %s:%d.", d.database, d.address, d.port)
	return nil
}

// drillGroup makes the security group of the restored database: PostgreSQL from the address
// ranges of the network, from the access ranges and from the group of the router, as the
// load balancer admits them, so that this machine reaches the database as it reaches the
// dashboard.
func (d *restoreDrill) drillGroup(ctx context.Context, name string) (string, error) {
	client, err := sdkClient(ctx, d.aws, "", newEC2)
	if err != nil {
		return "", err
	}
	ranges, err := d.networkRanges(ctx, client)
	if err != nil {
		return "", err
	}
	created, err := client.CreateSecurityGroup(ctx, &ec2.CreateSecurityGroupInput{
		GroupName: aws.String(name), VpcId: aws.String(d.vars.Network),
		Description: aws.String("The restore drill of the database of " + d.in.Env),
		TagSpecifications: []ec2types.TagSpecification{{
			ResourceType: ec2types.ResourceTypeSecurityGroup, Tags: ec2Tags(d.snapshotTags())}}})
	if err != nil {
		return "", fmt.Errorf("create the security group of the drill: %w", d.aws.sdkFailure(err))
	}
	group := aws.ToString(created.GroupId)
	rule := ec2types.IpPermission{IpProtocol: aws.String("tcp"), FromPort: aws.Int32(5432),
		ToPort: aws.Int32(5432)}
	for _, cidr := range append(ranges, d.vars.AccessCIDRs...) {
		rule.IpRanges = append(rule.IpRanges, ec2types.IpRange{CidrIp: aws.String(cidr)})
	}
	if d.vars.RouterGroup != "" {
		rule.UserIdGroupPairs = []ec2types.UserIdGroupPair{
			{GroupId: aws.String(d.vars.RouterGroup)}}
	}
	_, err = client.AuthorizeSecurityGroupIngress(ctx, &ec2.AuthorizeSecurityGroupIngressInput{
		GroupId: aws.String(group), IpPermissions: []ec2types.IpPermission{rule}})
	if err != nil {
		d.group = group
		return "", fmt.Errorf("let the drill reach its database: %w", d.aws.sdkFailure(err))
	}
	return group, nil
}

// networkRanges returns the associated address ranges of the network of the environment.
func (d *restoreDrill) networkRanges(ctx context.Context, client *ec2.Client) ([]string,
	error) {
	vpcs, err := d.aws.vpcs(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("read the network %s: %w", d.vars.Network, err)
	}
	for _, vpc := range vpcs {
		if vpc.ID == d.vars.Network {
			return slices.Compact(slices.Sorted(slices.Values(vpc.CIDRs))), nil
		}
	}
	return nil, fmt.Errorf("the network %s does not exist", d.vars.Network)
}

// verify connects to the restored database read-only, with the user and the password of
// the database that runs, and checks its audit chain. It writes nothing: the session is
// read-only, and it opens the database without the schema of the core.
func (d *restoreDrill) verify(ctx context.Context) error {
	stored, err := d.storedURL(ctx)
	if err != nil {
		return err
	}
	address, err := drillURL(stored, d.address, d.port)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", address)
	if err != nil {
		return fmt.Errorf("open the restored database: %w", err)
	}
	defer db.Close()
	reach, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := db.PingContext(reach); err != nil {
		var network *net.OpError
		if errors.As(err, &network) || reach.Err() != nil {
			return fmt.Errorf("this machine does not reach the restored database at %s:%d: "+
				"%w. The drill needs a path into the network %s, as the dashboard does: a "+
				"router, a VPN or a peering", d.address, d.port, err, d.vars.Network)
		}
		return fmt.Errorf("connect to the restored database: %w", err)
	}
	check, err := audit.New(db, nil).Verify()
	if err != nil {
		return fmt.Errorf("read the audit chain of the restored database: %w", err)
	}
	d.result.Events, d.result.HeadHash = check.Count, check.HeadHash
	if !check.OK {
		return fmt.Errorf("the audit chain of the restored database breaks at the event %d: %s",
			check.BrokenSeq, check.Reason)
	}
	d.log("The restored database holds an audit chain of %d events that verifies, with the "+
		"head %s.", check.Count, check.HeadHash)
	return nil
}

// storedURL reads the address of the database that runs from the settings of the core.
func (d *restoreDrill) storedURL(ctx context.Context) (string, error) {
	client, err := sdkClient(ctx, d.aws, "", newSSM)
	if err != nil {
		return "", err
	}
	name := parameterPath(d.in.Env) + "/" + "CLANKER_DATABASE_URL"
	answer, err := client.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(name),
		WithDecryption: aws.Bool(true)})
	if err != nil {
		return "", fmt.Errorf("read the setting %s: %w", name, d.aws.sdkFailure(err))
	}
	if answer.Parameter == nil || aws.ToString(answer.Parameter.Value) == "" {
		return "", fmt.Errorf("the setting %s is empty", name)
	}
	stored := aws.ToString(answer.Parameter.Value)
	d.redact.live.addValues(stored)
	if parsed, err := url.Parse(stored); err == nil && parsed.User != nil {
		password, _ := parsed.User.Password()
		d.redact.live.addValues(password)
	}
	return stored, nil
}

// drillURL returns the address of the database that runs with the host and the port of the
// restored one, and a session that only reads.
func drillURL(stored, host string, port int32) (string, error) {
	parsed, err := url.Parse(stored)
	if err != nil || parsed.Scheme != "postgres" || parsed.User == nil {
		return "", errors.New("the setting CLANKER_DATABASE_URL is not a postgres:// address " +
			"with a user")
	}
	parsed.Host = net.JoinHostPort(host, strconv.Itoa(int(port)))
	query := parsed.Query()
	query.Set("options", strings.TrimSpace(query.Get("options")+
		" -c default_transaction_read_only=on"))
	// libpq and pgx read a + as a plus, not as a space.
	parsed.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	return parsed.String(), nil
}

// remove deletes the restored database and the security group of the drill, and waits until
// RDS no longer knows the database. It does nothing for what the drill did not make.
func (d *restoreDrill) remove(ctx context.Context) error {
	if d.database != "" {
		if err := d.deleteDrillDatabase(ctx); err != nil {
			return err
		}
	}
	if d.group == "" {
		return nil
	}
	client, err := sdkClient(ctx, d.aws, "", newEC2)
	if err != nil {
		return err
	}
	if _, err := client.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{
		GroupId: aws.String(d.group)}); err != nil {
		return fmt.Errorf("delete the security group %s of the drill: %w", d.group,
			d.aws.sdkFailure(err))
	}
	d.log("Deleted the security group %s of the drill.", d.group)
	return nil
}

// deleteDrillDatabase deletes the restored database without a snapshot and waits until it
// is gone.
func (d *restoreDrill) deleteDrillDatabase(ctx context.Context) error {
	client, err := sdkClient(ctx, d.aws, "", newRDS)
	if err != nil {
		return err
	}
	if _, err := d.waitForDatabase(ctx, d.database, restoreTries, settled); err != nil {
		return err
	}
	_, err = client.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{
		DBInstanceIdentifier: aws.String(d.database), SkipFinalSnapshot: aws.Bool(true),
		DeleteAutomatedBackups: aws.Bool(true)})
	if err != nil {
		return fmt.Errorf("delete the restored database %s: %w", d.database,
			d.aws.sdkFailure(err))
	}
	gone, err := d.poll(ctx, restoreTries, func() (bool, error) {
		_, err := d.aws.dbInstance(ctx, d.database)
		if apiCode(err) == "DBInstanceNotFound" {
			return true, nil
		}
		return false, err
	})
	if err != nil {
		return fmt.Errorf("wait for the deletion of %s: %w", d.database, err)
	}
	if !gone {
		return fmt.Errorf("RDS still deletes the restored database %s after 60 minutes: "+
			"check that it goes away", d.database)
	}
	d.log("Deleted the restored database %s.", d.database)
	return nil
}
