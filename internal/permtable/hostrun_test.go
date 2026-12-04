package permtable_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// hostTable has the state of 50-app, a document of a pack, the calls of `clanker host run`
// that name the pack and one that does not, and a call of `clanker host snapshot`.
const hostTable = `
entries:
  - layer: 50-app
    roles: [planner, applier]
    resource: s3 backend
    phases: [state]
    actions: [s3:ListBucket]
    arn: "arn:{partition}:s3:::clanker-{env}-state-{account}"
    source: [test]
  - layer: 50-app
    roles: [applier]
    resource: aws_ssm_document
    phases: [create]
    actions: [ssm:CreateDocument]
    arn: "arn:{partition}:ssm:{region}:{account}:document/clanker-{env}-deploy-connect-vm"
    source: [test]
  - layer: 50-app
    roles: [applier]
    resource: clanker host run
    phases: [create, update, delete]
    actions: [ssm:SendCommand]
    arn: "arn:{partition}:ssm:{region}:{account}:document/clanker-{env}-deploy-{pack}"
    source: [test]
  - layer: 50-app
    roles: [applier]
    resource: clanker host run
    phases: [create, update, delete]
    actions: [ssm:GetCommandInvocation]
    arn: "*"
    source: [test]
  - layer: 50-app
    roles: [applier]
    resource: clanker host snapshot
    phases: [update]
    actions: [ec2:CreateSnapshot]
    arn: "arn:{partition}:ec2:{region}::snapshot/*"
    source: [test]
  - layer: 40-platform
    roles: [applier]
    resource: clanker host run
    phases: [create]
    actions: [ssm:SendCommand]
    arn: "arn:{partition}:ssm:{region}:{account}:document/other"
    source: [test]
`

func hostEntries(t *testing.T, layer string, changes ...permtable.Change) []string {
	t.Helper()
	table, err := permtable.Parse([]byte(hostTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	selected, _ := table.ApplyEntries(layer, changes)
	var found []string
	for _, entry := range selected.Entries {
		found = append(found, entry.Resource+" "+strings.Join(entry.Actions, ",")+" "+entry.ARN)
	}
	return found
}

const (
	deployDocument = "clanker host run ssm:SendCommand arn:{partition}:ssm:{region}:" +
		"{account}:document/clanker-{env}-deploy-"
	describeCalls = "clanker host run ssm:GetCommandInvocation *"
)

func TestAHostStepSelectsTheHostRunEntriesWithThePackOfItsModule(t *testing.T) {
	found := hostEntries(t, "50-app", permtable.Change{Type: "terraform_data",
		Action: "create", Address: `module.app_connect-vm.terraform_data.host_step["install"]`})
	for _, want := range []string{deployDocument + "connect-vm", describeCalls} {
		if !slices.Contains(found, want) {
			t.Errorf("entries %q lack %q", found, want)
		}
	}
	for _, entry := range found {
		if strings.Contains(entry, "snapshot") || strings.Contains(entry, "other") {
			t.Errorf("entry %q is not a call of a host step of 50-app", entry)
		}
	}
}

func TestEachPackGetsItsOwnDocumentAndTheLicenceStepAddsNoCopy(t *testing.T) {
	found := hostEntries(t, "50-app",
		permtable.Change{Type: "terraform_data", Action: "create",
			Address: `module.app_one.terraform_data.host_step["install"]`},
		permtable.Change{Type: "terraform_data", Action: "create",
			Address: `module.app_one.terraform_data.licence[0]`},
		permtable.Change{Type: "terraform_data", Action: "update",
			Address: `module.app_two.module.host.terraform_data.host_step["install"]`})
	for _, want := range []string{deployDocument + "one", deployDocument + "two"} {
		if got := count(found, want); got != 1 {
			t.Errorf("%d entries %q, want one; entries %q", got, want, found)
		}
	}
}

func count(list []string, want string) int {
	n := 0
	for _, item := range list {
		if item == want {
			n++
		}
	}
	return n
}

func TestOnlyAHostStepOf50AppSelectsHostRunEntries(t *testing.T) {
	for name, change := range map[string]permtable.Change{
		"another terraform_data": {Type: "terraform_data", Action: "create",
			Address: "module.app_x.terraform_data.wait"},
		"a step outside a pack module": {Type: "terraform_data", Action: "create",
			Address: "terraform_data.host_step"},
		"a resource of a pack that is not a step": {Type: "aws_ssm_document",
			Action: "create", Address: "module.app_x.aws_ssm_document.deploy"},
	} {
		found := hostEntries(t, "50-app", change)
		hasRun := slices.ContainsFunc(found, func(e string) bool {
			return strings.HasPrefix(e, "clanker host run")
		})
		if hasRun {
			t.Errorf("%s: entries %q, want no host run entry", name, found)
		}
	}
	if found := hostEntries(t, "40-platform", permtable.Change{Type: "terraform_data",
		Action: "create", Address: "module.app_x.terraform_data.host_step"}); len(found) != 0 {
		t.Errorf("40-platform entries %q, want none: only 50-app has host steps", found)
	}
}

func TestTheDestroyOfAHostStepSelectsTheHostRunEntriesOfThePhaseDelete(t *testing.T) {
	found := hostEntries(t, "50-app", permtable.Change{Type: "terraform_data",
		Action: "destroy", Address: "module.app_x.terraform_data.host_step"})
	if !slices.Contains(found, describeCalls) {
		t.Errorf("entries %q, want the host run entries", found)
	}
}

func TestTheChecksOfTheWholeTableUseTheExamplePack(t *testing.T) {
	table, err := permtable.Parse([]byte(hostTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(requests, func(r permtable.Request) bool {
		return strings.HasSuffix(r.Resource, "-deploy-connect-vm")
	}) {
		t.Errorf("requests %+v, want the document of the example pack connect-vm", requests)
	}
}
