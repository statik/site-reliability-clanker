package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcpaudit"
	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

const gcpAuditUsage = `usage:
  clanker gcp audit names --project ID
      check each permission name of the table with the IAM API
  clanker gcp audit roles --project ID [--out FILE]
      read the predefined roles of the snapshot from the IAM API, show what changed, and
      write a new snapshot to FILE
  clanker gcp audit troubleshoot --project ID --principal EMAIL --identity NAME
      [--env NAME] [--state-bucket NAME] [--node-account EMAIL] [--at TIME]
      ask Policy Troubleshooter whether the principal has the permissions of NAME (planner,
      applier-<layer> or person) in the table
  clanker gcp audit setup --project ID --render FILE [--yes-create]
  clanker gcp audit teardown --project ID --render FILE [--yes-delete]
      make or remove the service accounts and bindings of the agent identities that
      scripts/verify/gcp-permissions-check.sh --render planned for the project
Each command reads platform/stacks/gcp/permissions.yaml from the current directory; give
--table and --roles to read other files. Only setup and teardown change anything.`

// gcpProjectPattern is the form of the ID of a Google Cloud project.
var gcpProjectPattern = regexp.MustCompile(`^([a-z0-9.-]+:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// audit is `clanker gcp audit`: the live check of the Google Cloud permission table.
func (c gcpCommand) audit(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(gcpAuditUsage)
	}
	commands := map[string]func(context.Context, []string) error{"names": c.auditNames,
		"roles": c.auditRoles, "troubleshoot": c.auditTroubleshoot, "setup": c.auditSetup,
		"teardown": c.auditTeardown}
	command, found := commands[args[0]]
	if !found {
		return fmt.Errorf("command %q of clanker gcp audit does not exist\n%s", args[0],
			gcpAuditUsage)
	}
	return command(ctx, args[1:])
}

// auditFlags are the flags of every audit command.
type auditFlags struct {
	set       *flag.FlagSet
	project   string
	tablePath string
	rolesPath string
}

func newAuditFlags(name string) *auditFlags {
	f := &auditFlags{set: flag.NewFlagSet("clanker gcp audit "+name, flag.ContinueOnError)}
	f.set.StringVar(&f.project, "project", "", "ID of the Google Cloud project")
	f.set.StringVar(&f.tablePath, "table", gcppermtable.Path, "the permission table")
	f.set.StringVar(&f.rolesPath, "roles", gcppermtable.RolesPath, "the snapshot of the "+
		"predefined roles")
	return f
}

// parse parses the flags and checks the project.
func (f *auditFlags) parse(args []string) error {
	if err := parseGCP(f.set, args); err != nil {
		return err
	}
	if !gcpProjectPattern.MatchString(f.project) {
		return fmt.Errorf("%q is not the ID of a Google Cloud project\n%s", f.project,
			gcpAuditUsage)
	}
	return nil
}

func (f *auditFlags) table() (gcppermtable.Table, error) {
	table, err := gcppermtable.LoadTable(f.tablePath)
	if err != nil {
		return gcppermtable.Table{}, fmt.Errorf("%w; run the audit from the root of the "+
			"repository, or give --table", err)
	}
	return table, nil
}

// auditServices makes the clients of the audit with the credentials of this machine
// (gcpTokens), with the project as their quota project.
func (c gcpCommand) auditServices(ctx context.Context, project string) (gcpaudit.Services,
	error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return gcpaudit.Services{}, fmt.Errorf("find the home directory for the Google "+
			"credentials: %w", err)
	}
	tokens, err := gcpTokens(ctx, os.Getenv, home)
	if err != nil {
		return gcpaudit.Services{}, err
	}
	return gcpaudit.NewServices(ctx, tokens, project, c.google.Endpoints.APIs)
}

func (c gcpCommand) auditNames(ctx context.Context, args []string) error {
	f := newAuditFlags("names")
	if err := f.parse(args); err != nil {
		return err
	}
	table, err := f.table()
	if err != nil {
		return err
	}
	services, err := c.auditServices(ctx, f.project)
	if err != nil {
		return err
	}
	report, err := gcpaudit.CheckNames(ctx, services, f.project, table.Permissions())
	if err != nil {
		return err
	}
	gcpaudit.WriteNames(c.out, f.project, report)
	if problems := report.Problems(); problems > 0 {
		return fmt.Errorf("%d permission names are unknown or cannot be granted on the "+
			"project", problems)
	}
	return nil
}

func (c gcpCommand) auditRoles(ctx context.Context, args []string) error {
	f := newAuditFlags("roles")
	out := f.set.String("out", "", "write the new snapshot to this file")
	if err := f.parse(args); err != nil {
		return err
	}
	snapshot, err := gcppermtable.LoadRoles(f.rolesPath)
	if err != nil {
		return err
	}
	services, err := c.auditServices(ctx, f.project)
	if err != nil {
		return err
	}
	roles := slices.Sorted(maps.Keys(snapshot.Roles))
	fresh, err := gcpaudit.FetchRoles(ctx, services, f.project, roles)
	if err != nil {
		return err
	}
	c.writeRoleDiffs(gcpaudit.DiffRoles(snapshot.Roles, fresh), len(roles), snapshot.Source)
	if *out == "" {
		return nil
	}
	return writeSnapshot(*out, gcppermtable.RoleSnapshot{Roles: fresh,
		Source: "IAM API roles.get, " + time.Now().UTC().Format(time.DateOnly)})
}

func (c gcpCommand) writeRoleDiffs(diffs []gcpaudit.RoleDiff, count int, source string) {
	fmt.Fprintf(c.out, "Read %d predefined roles from the IAM API; %d differ from the "+
		"snapshot (source: %s).\n", count, len(diffs), source)
	for _, diff := range diffs {
		fmt.Fprintf(c.out, "\n%s\n", diff.Role)
		for _, permission := range diff.Added {
			fmt.Fprintln(c.out, "  + "+permission)
		}
		for _, permission := range diff.Removed {
			fmt.Fprintln(c.out, "  - "+permission)
		}
	}
}

func writeSnapshot(path string, snapshot gcppermtable.RoleSnapshot) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("write the snapshot: %w", err)
	}
	if err := gcppermtable.WriteRoles(file, snapshot); err != nil {
		file.Close()
		return fmt.Errorf("write the snapshot: %w", err)
	}
	return file.Close()
}

func (c gcpCommand) auditTroubleshoot(ctx context.Context, args []string) error {
	f := newAuditFlags("troubleshoot")
	principal := f.set.String("principal", "", "email of the service account or the "+
		"Google account to check")
	identity := f.set.String("identity", "", "whose entries to check: planner, "+
		"applier-<layer> or person")
	vars := gcppermtable.Vars{}
	f.set.StringVar(&vars.Env, "env", "", "environment, for the entries that name it")
	f.set.StringVar(&vars.StateBucket, "state-bucket", "", "state bucket of the environment")
	f.set.StringVar(&vars.NodeAccount, "node-account", "", "email of the node service account")
	at := f.set.String("at", "", "time of the request that the conditions see, RFC 3339; "+
		"now when empty")
	if err := f.parse(args); err != nil {
		return err
	}
	request, err := troubleshootRequest(f, *principal, *identity, *at)
	if err != nil {
		return err
	}
	table, err := f.table()
	if err != nil {
		return err
	}
	vars.Project = f.project
	request.Accesses = gcpaudit.Accesses(table, *identity, vars)
	if len(request.Accesses) == 0 {
		return fmt.Errorf("the table has no entry of %s", *identity)
	}
	services, err := c.auditServices(ctx, f.project)
	if err != nil {
		return err
	}
	outcomes, err := gcpaudit.Troubleshoot(ctx, services, request)
	if err != nil {
		return err
	}
	if refused := gcpaudit.WriteOutcomes(c.out, table, *principal, outcomes); refused > 0 {
		return fmt.Errorf("%d accesses of %s are refused or undecided", refused, *identity)
	}
	return nil
}

func troubleshootRequest(f *auditFlags, principal, identity, at string) (
	gcpaudit.TroubleshootRequest, error) {
	request := gcpaudit.TroubleshootRequest{Project: f.project, Principal: principal,
		At: time.Now()}
	if !strings.Contains(principal, "@") || identity == "" {
		return request, fmt.Errorf("troubleshoot needs --principal EMAIL and --identity\n%s",
			gcpAuditUsage)
	}
	if at != "" {
		parsed, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return request, fmt.Errorf("--at %q is not an RFC 3339 time, such as "+
				"2026-12-03T12:00:00Z", at)
		}
		request.At = parsed
	}
	return request, nil
}

func (c gcpCommand) auditSetup(ctx context.Context, args []string) error {
	return c.auditChange(ctx, "setup", "yes-create", args)
}

func (c gcpCommand) auditTeardown(ctx context.Context, args []string) error {
	return c.auditChange(ctx, "teardown", "yes-delete", args)
}

// auditChange runs the setup or the teardown. Without its confirmation flag it reads the
// project, prints the plan and refuses.
func (c gcpCommand) auditChange(ctx context.Context, name, confirm string,
	args []string) error {
	f := newAuditFlags(name)
	render := f.set.String("render", "", "output of scripts/verify/gcp-permissions-check.sh "+
		"--render for the project")
	yes := f.set.Bool(confirm, false, "change the project")
	if err := f.parse(args); err != nil {
		return err
	}
	if *render == "" {
		return fmt.Errorf("%s needs --render FILE\n%s", name, gcpAuditUsage)
	}
	plan, err := loadPlan(*render, f.project)
	if err != nil {
		return err
	}
	gcpaudit.WritePlan(c.out, plan)
	services, err := c.auditServices(ctx, f.project)
	if err != nil {
		return err
	}
	run := gcpaudit.Setup
	if name == "teardown" {
		run = gcpaudit.Teardown
	}
	err = run(ctx, services, plan, *yes)
	if errors.Is(err, gcpaudit.ErrNotConfirmed) {
		return fmt.Errorf("the %s changed nothing: add --%s to change the project %s", name,
			confirm, f.project)
	}
	if err == nil {
		fmt.Fprintf(c.out, "The %s of the project %s is done.\n", name, f.project)
	}
	return err
}

// loadPlan reads the planned bindings of the render and makes the plan of the setup.
func loadPlan(path, project string) (gcpaudit.Plan, error) {
	file, err := os.Open(path)
	if err != nil {
		return gcpaudit.Plan{}, fmt.Errorf("open the planned bindings: %w", err)
	}
	defer file.Close()
	rendered, err := gcppermtable.ReadRendered(file, "bindings")
	if err != nil {
		return gcpaudit.Plan{}, err
	}
	return gcpaudit.PlanFrom(rendered, project)
}
