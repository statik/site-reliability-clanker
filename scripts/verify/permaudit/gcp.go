package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

// runGCPCheck is `permaudit gcp-check`: the offline check of the Google Cloud table against
// the bindings that the module agent-identities plans.
func runGCPCheck(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("gcp-check", flag.ContinueOnError)
	plan := flags.String("plan", "", "output of tofu test -json -verbose of "+
		"platform/stacks/gcp/00-bootstrap/tests/permissions.tftest.hcl")
	runName := flags.String("run", "bindings", "run block of the test whose plan to read")
	tablePath := flags.String("table", gcppermtable.Path, "the table of needed permissions")
	rolesPath := flags.String("roles", gcppermtable.RolesPath, "the permissions of the "+
		"predefined roles")
	vars := gcppermtable.Vars{}
	flags.StringVar(&vars.Project, "project", "test-project", "project_id of the test")
	flags.StringVar(&vars.Env, "env", "test-env", "environment of the test")
	flags.StringVar(&vars.StateBucket, "state-bucket", "test-state", "state_bucket of the test")
	nodeIdentity := flags.String("node-identity", "node", "key of the service account of "+
		"the GKE nodes in the module")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *plan == "" {
		return errors.New("gcp-check needs -plan")
	}
	table, roles, rendered, err := loadGCPInputs(*tablePath, *rolesPath, *plan, *runName)
	if err != nil {
		return err
	}
	if account, found := rendered.Accounts[*nodeIdentity]; found {
		vars.NodeAccount = gcppermtable.AccountEmail(account, vars.Project)
	}
	report, err := gcppermtable.Check(table, rendered, roles, vars)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Offline check of %s against the bindings that agent-identities "+
		"plans for %s, with the roles of %s (source: %s).\n", *tablePath, vars.Project,
		*rolesPath, roles.Source)
	if problems := gcppermtable.WriteReport(stdout, table, report); problems > 0 {
		return fmt.Errorf("%d problems", problems)
	}
	fmt.Fprintln(stdout, "\nEach entry is granted or a known gap, and each sensitive "+
		"over-grant is listed.")
	return nil
}

// loadGCPInputs reads the table, the snapshot of the roles and the planned bindings.
func loadGCPInputs(tablePath, rolesPath, plan, run string) (gcppermtable.Table,
	gcppermtable.RoleSnapshot, gcppermtable.Rendered, error) {
	table, err := gcppermtable.LoadTable(tablePath)
	if err != nil {
		return gcppermtable.Table{}, gcppermtable.RoleSnapshot{}, gcppermtable.Rendered{}, err
	}
	roles, err := gcppermtable.LoadRoles(rolesPath)
	if err != nil {
		return gcppermtable.Table{}, gcppermtable.RoleSnapshot{}, gcppermtable.Rendered{}, err
	}
	rendered, err := readGCPRendered(plan, run)
	return table, roles, rendered, err
}

func readGCPRendered(path, run string) (gcppermtable.Rendered, error) {
	file, err := os.Open(path)
	if err != nil {
		return gcppermtable.Rendered{}, fmt.Errorf("open the tofu test output: %w", err)
	}
	defer file.Close()
	return gcppermtable.ReadRendered(file, run)
}
