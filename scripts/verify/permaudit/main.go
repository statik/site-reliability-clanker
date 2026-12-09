// Command permaudit checks the AWS permissions that the layers 10 to 50 need against the
// policies of the agent roles. The needs are in platform/stacks/aws/permissions.yaml.
//
//	permaudit gcp-check -plan FILE
//
// does the same offline for Google Cloud: it checks platform/stacks/gcp/permissions.yaml
// against the bindings that platform/modules/gcp/agent-identities plans, in the output of
// `tofu test -json -verbose` of platform/stacks/gcp/00-bootstrap/tests/permissions.tftest.hcl.
// scripts/verify/gcp-permissions-check.sh makes it and runs the check, in CI too.
//
//	permaudit check -plan FILE [-required-tag K=V]...
//
// evaluates each entry of the table offline against the policies that 00-bootstrap renders.
// FILE is the output of `tofu test -json -verbose` of
// platform/stacks/aws/00-bootstrap/tests/permissions.tftest.hcl;
// scripts/verify/aws-permissions-check.sh makes it and runs the check, in CI too.
//
//	permaudit simulate -env NAME -account ID -region REGION -out FILE [-required-tag K=V]...
//	    [-context K=V]...
//
// asks IAM (iam:SimulatePrincipalPolicy) for the decision of each entry for the planner and
// the applier roles of one environment, and writes a report to FILE, which must be outside
// any git checkout. It reads the credentials from the standard chain of the AWS SDK and
// changes nothing. It is a development tool: CI never runs it.
//
//	permaudit workload-calls -env NAME -region REGION -out DIR [-days N]
//
// reads from the event history of CloudTrail the calls that AWS and the controllers in the
// cluster made with the roles of 20-cluster in the last N days (at most 90), for
// platform/stacks/aws/workload-permissions.yaml (#356). It writes the events and summary.json
// to DIR, outside any git checkout and with mode 0700, and prints the summary with the
// account ID masked. It makes only reads (cloudtrail:LookupEvents, at most two calls a second
// in each region, ec2:DescribeNetworkInterfaces, ec2:DescribeSecurityGroups and
// sts:GetCallerIdentity) with the credentials of the standard chain. CI never runs it.
//
// Each -required-tag is a tag that the organization requires, which every layer adds to the
// default tags of its provider (the variable required_tags). It joins the request tags and
// aws:TagKeys of each entry that carries the default tags.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "permaudit:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: permaudit check|simulate|workload-calls|gcp-check [flags]; " +
			"see -h of each")
	}
	switch args[0] {
	case "check":
		return runCheck(args[1:], stdout)
	case "simulate":
		return runSimulate(ctx, args[1:], stdout)
	case "workload-calls":
		return runWorkloadCalls(ctx, args[1:], stdout)
	case "gcp-check":
		return runGCPCheck(args[1:], stdout)
	}
	return fmt.Errorf("unknown command %q: use check, simulate, workload-calls or gcp-check",
		args[0])
}

func runCheck(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	plan := flags.String("plan", "", "output of tofu test -json -verbose of "+
		"00-bootstrap/tests/permissions.tftest.hcl")
	runName := flags.String("run", "policies", "run block of the test whose plan to read")
	tablePath := flags.String("table", permtable.Path, "the table of needed actions")
	workloadPath := flags.String("workload-table", permtable.WorkloadPath,
		"the table of the calls of the roles of 20-cluster")
	vars := permtable.Vars{}
	flags.StringVar(&vars.Env, "env", "test-env", "env_name of the test")
	flags.StringVar(&vars.Account, "account", "000000000000", "account of the test")
	flags.StringVar(&vars.Region, "region", "us-east-1", "region of the test")
	flags.StringVar(&vars.Partition, "partition", "aws", "partition of the test")
	flags.StringVar(&vars.ZoneID, "zone-id", "Z00000000000TEST", "dns_zone_id of the test")
	flags.StringVar(&vars.AppDomain, "app-domain", "src-test-env.example.test",
		"app_domain of the test")
	tags := tagFlags{}
	flags.Var(tags, "required-tag", requiredTagUsage)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *plan == "" {
		return errors.New("check needs -plan")
	}
	table, requests, err := loadRequests(*tablePath, vars, tags)
	if err != nil {
		return err
	}
	file, err := os.Open(*plan)
	if err != nil {
		return fmt.Errorf("open the tofu test output: %w", err)
	}
	defer file.Close()
	rendered, err := ReadRendered(file, *runName)
	if err != nil {
		return err
	}
	verdicts, err := CheckOffline(table, requests, rendered.Agents)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Offline check of %s: %d entries, %d calls, against the policies "+
		"that 00-bootstrap renders for %s.\n", *tablePath, len(table.Entries), len(requests),
		vars.Env)
	failures := WriteOfflineReport(stdout, table, verdicts)
	workloadFailures, err := checkWorkloadTable(*workloadPath, vars, rendered.Workload, stdout)
	if err != nil {
		return err
	}
	if failures+workloadFailures > 0 {
		return fmt.Errorf("%d calls fail the check", failures+workloadFailures)
	}
	fmt.Fprintln(stdout, "\nEvery call of the table is allowed or a known gap, and no Deny "+
		"refuses a call of the roles of 20-cluster.")
	return nil
}

// checkWorkloadTable checks the table of the roles of 20-cluster and returns the number of
// calls that fail.
func checkWorkloadTable(path string, vars permtable.Vars, roles RenderedRoles,
	stdout io.Writer) (int, error) {
	table, err := permtable.LoadWorkloadTable(path)
	if err != nil {
		return 0, err
	}
	requests, err := table.Requests(vars)
	if err != nil {
		return 0, err
	}
	verdicts, err := CheckWorkload(requests, roles)
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(stdout, "\nOffline check of %s: %d entries, %d calls, against the boundary "+
		"and clanker-%s-scope-workload. The AWS managed policies of the roles are not part of "+
		"it.\n", path, len(table.Entries), len(requests), vars.Env)
	return WriteWorkloadReport(stdout, table, verdicts), nil
}

func loadRequests(path string, vars permtable.Vars, tags map[string]string) (permtable.Table,
	[]permtable.Request, error) {
	table, err := permtable.LoadTable(path)
	if err != nil {
		return permtable.Table{}, nil, err
	}
	requests, err := table.Requests(vars, tags)
	return table, requests, err
}

const requiredTagUsage = "KEY=VALUE of a tag that the organization requires on what the " +
	"layers create (the variable required_tags of the layers); repeat for each tag"

// tagFlags collects KEY=VALUE flags, such as -required-tag and -context.
type tagFlags map[string]string

func (t tagFlags) String() string { return fmt.Sprint(map[string]string(t)) }

func (t tagFlags) Set(value string) error {
	key, tagValue, found := strings.Cut(value, "=")
	if !found || key == "" {
		return fmt.Errorf("give KEY=VALUE, not %q", value)
	}
	t[key] = tagValue
	return nil
}

type simulateOptions struct {
	vars      permtable.Vars
	tablePath string
	out       string
	tags      tagFlags
	context   tagFlags
}

func parseSimulate(args []string) (simulateOptions, error) {
	flags := flag.NewFlagSet("simulate", flag.ContinueOnError)
	opts := simulateOptions{tags: tagFlags{}, context: tagFlags{}}
	flags.StringVar(&opts.vars.Env, "env", "", "env_name of the environment")
	flags.StringVar(&opts.vars.Account, "account", "", "AWS account ID of the environment")
	flags.StringVar(&opts.vars.Region, "region", "", "AWS region of the environment")
	flags.StringVar(&opts.vars.Partition, "partition", "aws", "AWS partition")
	flags.StringVar(&opts.vars.ZoneID, "zone-id", "", "ID of the Route 53 zone of the record "+
		"of the applications (dns_zone_id of 00-bootstrap); without it and -app-domain the "+
		"calls of the record are left out")
	flags.StringVar(&opts.vars.AppDomain, "app-domain", "", "app_domain of 00-bootstrap")
	flags.StringVar(&opts.tablePath, "table", permtable.Path, "the table of needed actions")
	flags.StringVar(&opts.out, "out", "", "report file, outside any git checkout")
	flags.Var(opts.tags, "required-tag", requiredTagUsage)
	flags.Var(opts.context, "context", "KEY=VALUE of a context key that every request has, "+
		"for example aws:RequestedRegion=REGION; repeat for each key")
	if err := flags.Parse(args); err != nil {
		return simulateOptions{}, err
	}
	if opts.vars.Env == "" || opts.vars.Account == "" || opts.vars.Region == "" {
		return simulateOptions{}, errors.New("simulate needs -env, -account and -region")
	}
	if (opts.vars.ZoneID == "") != (opts.vars.AppDomain == "") {
		return simulateOptions{}, errors.New("give -zone-id and -app-domain together, or " +
			"neither")
	}
	out, err := CheckOutputPath(opts.out)
	if err != nil {
		return simulateOptions{}, err
	}
	opts.out = out
	return opts, nil
}

func runSimulate(ctx context.Context, args []string, stdout io.Writer) error {
	opts, err := parseSimulate(args)
	if err != nil {
		return err
	}
	table, requests, err := loadRequests(opts.tablePath, opts.vars, opts.tags)
	if err != nil {
		return err
	}
	requests = permtable.AddContext(requests, opts.context)
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(opts.vars.Region))
	if err != nil {
		return fmt.Errorf("load the AWS credentials: %w", err)
	}
	if err := checkAccount(ctx, sts.NewFromConfig(cfg), opts.vars.Account); err != nil {
		return err
	}
	simulation := permtable.Simulator{IAM: iam.NewFromConfig(cfg),
		RoleARN: func(role string) string { return permtable.RoleARN(opts.vars, role) }}
	verdicts := simulation.Run(ctx, table, requests)
	return writeLive(opts, table, requests, verdicts, stdout)
}

// callerIdentity is the part of the STS client that the audit calls.
type callerIdentity interface {
	GetCallerIdentity(ctx context.Context, input *sts.GetCallerIdentityInput,
		optFns ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
}

// checkAccount refuses credentials of another account than -account: the role ARNs would
// name roles that the simulation cannot read.
func checkAccount(ctx context.Context, client callerIdentity, account string) error {
	identity, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return fmt.Errorf("check the AWS credentials with sts:GetCallerIdentity: %w", err)
	}
	if got := aws.ToString(identity.Account); got != account {
		return fmt.Errorf("the AWS credentials belong to the account %s, not to -account %s",
			got, account)
	}
	return nil
}

func writeLive(opts simulateOptions, table permtable.Table, requests []permtable.Request,
	verdicts []permtable.LiveVerdict, stdout io.Writer) error {
	file, err := os.OpenFile(opts.out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("write the report: %w", err)
	}
	fmt.Fprintf(file, "AWS permission audit of the environment %s in the account %s, %s\n",
		opts.vars.Env, opts.vars.Account, opts.vars.Region)
	fmt.Fprintf(file, "Table %s: %d entries, %d simulated calls.\n\n%s", opts.tablePath,
		len(table.Entries), len(requests), SimulationLimits)
	failures := WriteLiveReport(file, table, verdicts)
	if err := file.Close(); err != nil {
		return fmt.Errorf("write the report: %w", err)
	}
	fmt.Fprintf(stdout, "Simulated %d calls; %d fail. The report is %s\n", len(requests),
		failures, opts.out)
	if failures > 0 {
		return fmt.Errorf("%d calls fail the simulation", failures)
	}
	return nil
}
