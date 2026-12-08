package stack

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// runnerAccountUses are the only places of the home stack on Google Cloud that may name a
// runner account: the job of its identity runs as it, and the setting of the runners gives
// its email and unique ID to the core.
var runnerAccountUses = []string{
	"resource google_cloud_run_v2_job runner: service_account",
	"locals: runner_setting",
}

// TestNoPartOfTheGCPHomeStackButTheJobsNamesARunnerAccount reads the code: a binding that
// gave a runner account a role would have to name the account, and any program of a job can
// get the token of its account from the metadata server.
func TestNoPartOfTheGCPHomeStackButTheJobsNamesARunnerAccount(t *testing.T) {
	files, err := GCP()
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(files, "*.tf")
	if err != nil {
		t.Fatal(err)
	}
	uses := []string{}
	for _, name := range names {
		text, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		file, diags := hclsyntax.ParseConfig(text, filepath.Base(name), hcl.InitialPos)
		if diags.HasErrors() {
			t.Fatal(diags)
		}
		for _, block := range file.Body.(*hclsyntax.Body).Blocks {
			where := strings.Join(append([]string{block.Type}, block.Labels...), " ")
			uses = append(uses, runnerAccountsIn(block.Body, where)...)
		}
	}
	slices.Sort(uses)
	want := slices.Sorted(slices.Values(runnerAccountUses))
	if !slices.Equal(slices.Compact(uses), want) {
		t.Errorf("google_service_account.runner is named in %q, want only %q", uses, want)
	}
}

// runnerAccountsIn returns the attributes of body and of its nested blocks that name
// google_service_account.runner, as "<block>: <attribute>".
func runnerAccountsIn(body *hclsyntax.Body, where string) []string {
	found := []string{}
	for name, attribute := range body.Attributes {
		for _, reference := range attribute.Expr.Variables() {
			if len(reference) < 2 {
				continue
			}
			step, isAttribute := reference[1].(hcl.TraverseAttr)
			if reference.RootName() == "google_service_account" && isAttribute &&
				step.Name == "runner" {
				found = append(found, where+": "+name)
			}
		}
	}
	for _, nested := range body.Blocks {
		found = append(found, runnerAccountsIn(nested.Body, where)...)
	}
	return found
}
