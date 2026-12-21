package orchestrator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// fakeHostStore keeps the parameters of the hosts in memory.
type fakeHostStore struct {
	mu      sync.Mutex
	values  map[string]string
	deleted []string
	err     error
}

func (f *fakeHostStore) Put(_ context.Context, name, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.values[name] = value
	return nil
}

func (f *fakeHostStore) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.values, name)
	f.deleted = append(f.deleted, name)
	return f.err
}

// testSecrets makes the generated inputs and the revisions with a fixed key.
type testSecrets struct{}

func (testSecrets) Generated(name, input string) (string, error) {
	return packinputs.Generated([]byte("test-signing-key"), name, input)
}

func (testSecrets) Revision(values map[string]string) uint32 {
	return packinputs.Revision([]byte("test-signing-key"), values)
}

const (
	// The licence file of the tests is a marker with no form of a real licence.
	testLicenceFile = "valid-licence\nsecret-line-of-the-test-licence-0042\n"
	testLicenceKey  = "TEST-KEY-0042-ABCD"
	ledgerFile      = "/clanker-host/aws-sandbox/ledger/inputs/license-file"
	ledgerKey       = "/clanker-host/aws-sandbox/ledger/inputs/license-key"
	ledgerAdmin     = "/clanker-host/aws-sandbox/ledger/inputs/admin-password"
	// licencePlan creates the step licence of the host pack ledger, and nothing else.
	licencePlan = `{"resource_changes":[{"address":"module.app_ledger.terraform_data.licence[0]",` +
		`"mode":"managed","type":"terraform_data","name":"licence","change":` +
		`{"actions":["create"],"before":null,"after":{"input":7}}}]}`
)

// hostOrchestrator has the environment aws-sandbox with the example pack and the host pack
// ledger installed and applied, from a 50-app with the output of the revisions of the
// hosts, and the runners answer each plan with the step licence of ledger.
func hostOrchestrator(t *testing.T) (*Orchestrator, *fakeRunners, *fakeHostStore) {
	t.Helper()
	o, runners := cloudOrchestrator(t, sandbox, &sessionIssuer{}, Layers[:5]...)
	o.Catalog = map[string]CatalogPack{"paperboat": {Pack: packtest.Example(t)},
		"ledger": {Pack: packtest.Host(t)}}
	for _, name := range []string{"paperboat", "ledger"} {
		if err := o.AddInstalledPack(InstalledPack{Env: sandbox.Name, Name: name,
			WorkItem: "WI-0001"}); err != nil {
			t.Fatal(err)
		}
	}
	appOutputs(t, o, map[string]any{})
	hosts := &fakeHostStore{values: map[string]string{}}
	o.HostInputs, o.InputSecrets = hosts, testSecrets{}
	plan := []byte("the plan of the step licence")
	runners.result = jobspec.Result{Plan: plan, PlanSHA256: jobspec.SHA256(plan),
		PlanJSON: []byte(licencePlan)}
	t.Cleanup(o.WaitForApplies)
	return o, runners, hosts
}

// appOutputs records an apply of 50-app that brought the revisions to the hosts.
func appOutputs(t *testing.T, o *Orchestrator, revisions map[string]any) {
	t.Helper()
	if err := store.SetLayerOutputs(o.DB, sandbox.Name, AppLayer, map[string]any{
		"ledger_version": "4.2.1", hostInputsOutput: revisions}, "then"); err != nil {
		t.Fatal(err)
	}
}

func encoded(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }

// A licence that a person gives after the install goes into the parameters of the host,
// with the generated password of the first administrator, and the work item of new inputs
// plans 50-app only, with the revision of the inputs for the step licence.
func TestALicenceGivenLaterPlansTheStepLicenceOfItsHost(t *testing.T) {
	o, runners, hosts := hostOrchestrator(t)
	given, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-file": encoded(testLicenceFile)}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if given.WorkItem == nil || !slices.Equal(given.Given, []string{"license-file"}) {
		t.Fatalf("GiveInputs() = %+v", given)
	}
	wi := *given.WorkItem
	if wi.Kind != KindPackInputs || !slices.Equal(wi.Layers, []string{AppLayer}) ||
		!slices.Equal(wi.Packs, []string{"ledger"}) ||
		wi.Title != "Apply the new inputs of Ledger" {
		t.Errorf("work item = %+v", wi)
	}
	admin, _ := testSecrets{}.Generated("ledger", "admin-password")
	want := map[string]string{ledgerFile: testLicenceFile, ledgerAdmin: admin}
	if !maps.Equal(hosts.values, want) || !slices.Equal(hosts.deleted, []string{ledgerKey}) {
		t.Errorf("parameters = %v, deleted %v", hosts.values, hosts.deleted)
	}
	o.WaitForApplies()
	revision := testSecrets{}.Revision(ledgerValues(admin))
	jobs := runners.jobs
	if len(jobs) != 1 || jobs[0].Layer != AppLayer ||
		jobs[0].Variables[hostInputsVariable] != fmt.Sprintf(`{"ledger":%d}`, revision) {
		t.Fatalf("jobs = %+v, want one plan of 50-app with the revision %d", jobs, revision)
	}
	if state := storedState(t, o, wi.ID); state == StateFailed || state == StateDetected {
		t.Errorf("the plan of the step licence ended %s", state)
	}
	checkNoValueInEvents(t, o, testLicenceFile, "secret-line-of-the-test-licence-0042", admin)
}

// ledgerValues are the values whose revision 50-app gets: the file and the password.
func ledgerValues(admin string) map[string]string {
	return map[string]string{"license-file": testLicenceFile, "admin-password": admin}
}

// checkNoValueInEvents fails when an event of the audit log holds a value.
func checkNoValueInEvents(t *testing.T, o *Orchestrator, values ...string) {
	t.Helper()
	rows, err := o.DB.Query(`SELECT type, summary, data FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, summary, data string
		if err := rows.Scan(&kind, &summary, &data); err != nil {
			t.Fatal(err)
		}
		for _, value := range values {
			if strings.Contains(summary+data, value) {
				t.Errorf("the event %s holds a value: %s %s", kind, summary, data)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// The plan of a licence given later may only run the step licence of its host: an install
// again, a new document or a change of another pack is outside its scope.
func TestThePlanOfANewLicenceRunsOnlyTheStepLicence(t *testing.T) {
	o, _, _ := hostOrchestrator(t)
	wi := WorkItem{Kind: KindPackInputs, Packs: []string{"ledger"}}
	change := func(address string, action planfacts.Action) planfacts.Facts {
		return planfacts.Facts{Resources: []planfacts.ResourceChange{{Address: address,
			Action: action}}}
	}
	if err := o.checkScope(wi, AppLayer, change(
		"module.app_ledger.terraform_data.licence[0]", "create")); err != nil {
		t.Errorf("the step licence: %v", err)
	}
	for _, address := range []string{`module.app_ledger.terraform_data.host_step["install"]`,
		"module.app_ledger.aws_ssm_document.deploy", "module.app_paperboat.helm_release.app"} {
		if err := o.checkScope(wi, AppLayer, change(address, "replace")); !errors.Is(err,
			errOutsideScope) {
			t.Errorf("%s: %v", address, err)
		}
	}
	// A pack on Kubernetes in the same work item keeps the scope of its module.
	both := WorkItem{Kind: KindPackInputs, Packs: []string{"paperboat", "ledger"}}
	if err := o.checkScope(both, AppLayer, change("module.app_paperboat.helm_release.app",
		"update")); err != nil {
		t.Errorf("a pack on Kubernetes: %v", err)
	}
}

// After the apply of 50-app the licence is on the host: the pack needs no licence, and no
// new work item opens.
func TestALicenceOnTheHostNeedsNoWorkItem(t *testing.T) {
	o, _, _ := hostOrchestrator(t)
	p := o.Catalog["ledger"].Pack
	licence, takes, err := HostLicence(o.DB, sandbox.Name, p)
	if err != nil || !takes || !licence.Needed || len(licence.Given) != 0 {
		t.Fatalf("before = %+v, %t, %v", licence, takes, err)
	}
	given, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-key": testLicenceKey}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	record, err := o.hostRecord(sandbox.Name, "ledger")
	if err != nil {
		t.Fatal(err)
	}
	appliedBy(t, o, *given.WorkItem, map[string]any{"ledger": float64(record.Revision)})
	if err := o.setState(given.WorkItem, StateDone, "orchestrator", "verified"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	licence, _, err = HostLicence(o.DB, sandbox.Name, p)
	if err != nil || licence.Needed || !slices.Equal(licence.Given, []string{"license-key"}) ||
		licence.GivenBy != "alice" {
		t.Errorf("after = %+v, %v", licence, err)
	}
	if wi, found, err := o.ApplyNewInputs(sandbox.Name); err != nil || found {
		t.Errorf("ApplyNewInputs() = %+v, %t, %v", wi, found, err)
	}
	if n := inputItems(t, o); n != 1 {
		t.Errorf("%d work items of new inputs, want 1", n)
	}
}

// appliedBy records a successful apply of 50-app by a work item, with the revisions that
// it brought to the hosts.
func appliedBy(t *testing.T, o *Orchestrator, wi WorkItem, revisions map[string]any) {
	t.Helper()
	job, log, err := o.startJob(wi, AppLayer, "apply", "")
	if err != nil {
		t.Fatal(err)
	}
	o.endJob(job, log, nil)
	appOutputs(t, o, revisions)
}

// inputItems counts the work items of new inputs.
func inputItems(t *testing.T, o *Orchestrator) int {
	t.Helper()
	items, err := o.List()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, wi := range items {
		if wi.Kind == KindPackInputs {
			n++
		}
	}
	return n
}

// A work item of new inputs that ended without an apply of 50-app, such as one whose plan
// changed nothing, opens no new one: the same work item would open again and again.
func TestNewInputsThatAppliedNothingOpenNoNewWorkItem(t *testing.T) {
	o, _, _ := hostOrchestrator(t)
	given, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-key": testLicenceKey}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if err := o.setState(given.WorkItem, StateDone, "orchestrator", "verified"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if n := inputItems(t, o); n != 1 {
		t.Errorf("%d work items of new inputs, want 1", n)
	}
}

// A licence given while the work item of new inputs ran, after its plan, follows it: that
// work item applied the revision before.
func TestALicenceGivenDuringTheWorkItemOfInputsFollowsIt(t *testing.T) {
	o, _, _ := hostOrchestrator(t)
	first, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-key": testLicenceKey}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	before, _ := o.hostRecord(sandbox.Name, "ledger")
	second, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-file": encoded(testLicenceFile)}, "bob")
	if err != nil || second.WorkItem != nil {
		t.Fatalf("GiveInputs() = %+v, %v", second, err)
	}
	appliedBy(t, o, *first.WorkItem, map[string]any{"ledger": float64(before.Revision)})
	if err := o.setState(first.WorkItem, StateDone, "orchestrator", "verified"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if n := inputItems(t, o); n != 2 {
		t.Errorf("%d work items of new inputs, want 2", n)
	}
}

// A key after a file replaces the file: the host would otherwise keep the file, which
// wins over a key.
func TestAKeyAfterAFileRemovesTheFile(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	first, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-file": encoded(testLicenceFile)}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if err := o.setState(first.WorkItem, StateRejected, "alice", "a key instead"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	before, _ := o.hostRecord(sandbox.Name, "ledger")
	if _, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-key": testLicenceKey}, "bob"); err != nil {
		t.Fatal(err)
	}
	after, _ := o.hostRecord(sandbox.Name, "ledger")
	if _, kept := hosts.values[ledgerFile]; kept || hosts.values[ledgerKey] != testLicenceKey {
		t.Errorf("parameters = %v", hosts.values)
	}
	if after.Revision == before.Revision || !slices.Equal(after.Given, []string{"license-key"}) {
		t.Errorf("record before %+v, after %+v", before, after)
	}
}

func TestGiveInputsRefusesWhatAHostCannotTake(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	big := encoded(strings.Repeat("x", MaxHostFile+1))
	cases := map[string]struct {
		name   string
		values map[string]string
		want   string
	}{
		"a pack on Kubernetes": {"paperboat", map[string]string{"license-key": "x"},
			"only for a host pack on AWS"},
		"a pack that is not installed": {"connect", map[string]string{"license-key": "x"},
			"has no pack"},
		"no value":         {"ledger", map[string]string{}, "give at least one input"},
		"an unknown input": {"ledger", map[string]string{"token": "x"}, `no input "token"`},
		"a generated input": {"ledger", map[string]string{"admin-password": "mine"},
			`no input "admin-password"`},
		"a file over 4 KB":   {"ledger", map[string]string{"license-file": big}, "at most 4096"},
		"a file not base64":  {"ledger", map[string]string{"license-file": "%%%"}, "not base64"},
		"a key on two lines": {"ledger", map[string]string{"license-key": "a\nb"}, "one line"},
		"a file not in UTF-8": {"ledger",
			map[string]string{"license-file": encoded("\xff\xfe")}, "UTF-8"},
	}
	for name, c := range cases {
		_, err := o.GiveInputs(context.Background(), sandbox.Name, c.name, c.values, "alice")
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if len(hosts.values) != 0 || len(hosts.deleted) != 0 {
		t.Errorf("a refused input reached the host: %v, deleted %v", hosts.values, hosts.deleted)
	}
	o.HostInputs = nil
	_, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-key": testLicenceKey}, "alice")
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("a core with no store of the hosts: %v", err)
	}
}

// A store that refuses the write, as before the installer gave the role of the core its
// right, leaves no record and opens no work item.
func TestARefusedWriteLeavesNoRecord(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	hosts.err = errors.New("AccessDeniedException: the role of the core may not write")
	_, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-key": testLicenceKey}, "alice")
	if err == nil || !strings.Contains(err.Error(), "AccessDeniedException") ||
		strings.Contains(err.Error(), testLicenceKey) {
		t.Fatalf("GiveInputs() = %v", err)
	}
	if record, _ := o.hostRecord(sandbox.Name, "ledger"); record.Revision != 0 {
		t.Errorf("record = %+v", record)
	}
	if items, _ := o.List(); len(items) != 0 {
		t.Errorf("work items = %+v", items)
	}
}

// While a work item changes 50-app, the licence waits; when that work item ends, the core
// opens the work item that brings it.
func TestALicenceGivenDuringOtherWorkFollowsIt(t *testing.T) {
	o, _, _ := hostOrchestrator(t)
	update, err := o.Create(NewWorkItem{Title: "Update the platform code", Kind: "change",
		Env: sandbox.Name, Layers: []string{AppLayer}, Actor: "orchestrator"})
	if err != nil {
		t.Fatal(err)
	}
	given, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-key": testLicenceKey}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if given.WorkItem != nil || !strings.Contains(given.Note, update.ID+" is open") {
		t.Fatalf("GiveInputs() = %+v", given)
	}
	if err := o.setState(&update, StateDone, "orchestrator", "verified"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	items, err := o.List()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(items, func(wi WorkItem) bool {
		return wi.Kind == KindPackInputs && slices.Equal(wi.Packs, []string{"ledger"})
	}) {
		t.Errorf("no work item of the new inputs after the update: %+v", items)
	}
}

// The jobs get the revision of a host pack that a work item adds now, which is not
// installed yet, so that its first apply runs the step licence after the install.
func TestTheJobsGetTheRevisionOfAPackThatIsAdded(t *testing.T) {
	o, _, _ := hostOrchestrator(t)
	if err := o.RemoveInstalledPack(sandbox.Name, "ledger"); err != nil {
		t.Fatal(err)
	}
	record, err := o.saveHostInputs(context.Background(), sandbox.Name,
		o.Catalog["ledger"].Pack, map[string]string{"license-key": testLicenceKey}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	variables, err := o.layerInputs(o.Envs[sandbox.Name])
	if err != nil {
		t.Fatal(err)
	}
	revisions := map[string]uint32{}
	if err := json.Unmarshal([]byte(variables[hostInputsVariable]), &revisions); err != nil ||
		revisions["ledger"] != record.Revision {
		t.Errorf("variables = %v, %v", variables, err)
	}
	if local, err := o.layerInputs(localEnv); err != nil || local[hostInputsVariable] != "" {
		t.Errorf("the local target got the revisions: %v, %v", local, err)
	}
}

// A removed host pack leaves no input on the parameters of its host and no record, so that
// a trial licence does not reach the machine of a later addition.
func TestARemovedHostPackLeavesNoInput(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	if _, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-file": encoded(testLicenceFile)}, "alice"); err != nil {
		t.Fatal(err)
	}
	o.forgetHostInputs(context.Background(), sandbox.Name, o.Catalog["ledger"].Pack)
	if len(hosts.values) != 0 {
		t.Errorf("parameters left: %v", hosts.values)
	}
	if record, _ := o.hostRecord(sandbox.Name, "ledger"); record.Revision != 0 {
		t.Errorf("record left: %+v", record)
	}
}

func TestAPackOnKubernetesTakesNoInputWithItsAddition(t *testing.T) {
	o := packsOrchestrator(t, "apps.example.test")
	o.HostInputs, o.InputSecrets = &fakeHostStore{values: map[string]string{}}, testSecrets{}
	_, err := o.AddPackWith(context.Background(), "local", "connect", "alice",
		map[string]string{"license-key": "x"})
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("AddPackWith() = %v", err)
	}
}

// stepLog is the log of an apply of 50-app as OpenTofu prints the output of the steps of
// two host packs: the install of ledger and then its step licence, and the install of
// another pack.
const stepLog = `module.app_ledger.terraform_data.host_step["install"] (local-exec): ==> Start
module.app_ledger.terraform_data.host_step["install"] (local-exec): --- licence status of ledger
module.app_ledger.terraform_data.host_step["install"] (local-exec): Trial-Type: Verified
module.app_ledger.terraform_data.host_step["install"] (local-exec): Status: Expired
module.app_ledger.terraform_data.host_step["install"] (local-exec): --- end of the licence status of ledger
module.app_ledger.terraform_data.licence[0] (local-exec): --- licence status of ledger
module.app_ledger.terraform_data.licence[0] (local-exec): License-Key: (not shown)
module.app_ledger.terraform_data.licence[0] (local-exec): Status: Activated
module.app_ledger.terraform_data.licence[0] (local-exec): --- end of the licence status of ledger
--- licence status of other
Status: Expired
`

func TestTheStatusOfTheLicenceIsTheLastOneOfTheLog(t *testing.T) {
	got := parseLicenceStatus(stepLog)
	want := []string{"License-Key: (not shown)", "Status: Activated"}
	if len(got) != 1 || !slices.Equal(got["ledger"], want) {
		t.Errorf("parseLicenceStatus() = %q, want only ledger with %q: a status without its "+
			"end is not complete", got, want)
	}
}

// The core keeps the status of the licence from the log of an apply of 50-app, also of an
// apply that failed, and the Overview shows it.
func TestTheStatusOfTheLicenceComesFromTheApplyOf50App(t *testing.T) {
	o, _, _ := hostOrchestrator(t)
	wi, err := o.Create(NewWorkItem{Title: "Update", Kind: "change", Env: sandbox.Name,
		Layers: []string{AppLayer}, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	job, log, err := o.startJob(wi, AppLayer, "apply", "")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(log, stepLog)
	o.endJob(job, log, errors.New("the step licence failed"))
	o.recordLicenceStatus(wi, job.ID)
	licence, _, err := HostLicence(o.DB, sandbox.Name, o.Catalog["ledger"].Pack)
	if err != nil || !slices.Equal(licence.Status, []string{"License-Key: (not shown)",
		"Status: Activated"}) || licence.StatusWorkItem != wi.ID {
		t.Errorf("licence = %+v, %v", licence, err)
	}
}

// keySettings gives the host packs the licence key as a setting of the core has it.
func keySettings(key string) func(pack.Pack) map[string]string {
	return func(pack.Pack) map[string]string { return map[string]string{"license-key": key} }
}

// giveSettings gives the host packs the licence key of the settings, and returns the revision
// of the inputs of ledger.
func giveSettings(t *testing.T, o *Orchestrator, key string) uint32 {
	t.Helper()
	o.HostSettings = keySettings(key)
	if err := o.GiveHostSettings(context.Background(), sandbox.Name); err != nil {
		t.Fatal(err)
	}
	record, err := o.hostRecord(sandbox.Name, "ledger")
	if err != nil {
		t.Fatal(err)
	}
	return record.Revision
}

// The licence key of the settings reaches an installed host pack through the work item of new
// inputs, and a new key replaces it.
func TestTheSettingsGiveAHostPackItsLicence(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	first := giveSettings(t, o, testLicenceKey)
	if hosts.values[ledgerKey] != testLicenceKey || first == 0 {
		t.Errorf("parameters = %v, revision %d", hosts.values, first)
	}
	wi, found, err := o.ApplyNewInputs(sandbox.Name)
	if err != nil || !found || !slices.Equal(wi.Packs, []string{"ledger"}) {
		t.Errorf("ApplyNewInputs() = %+v, %t, %v", wi, found, err)
	}
	second := giveSettings(t, o, "TEST-KEY-0043-EFGH")
	if hosts.values[ledgerKey] != "TEST-KEY-0043-EFGH" || second == first {
		t.Errorf("parameters = %v, revisions %d and %d", hosts.values, first, second)
	}
}

func TestTheSameSettingIsNotWrittenAgain(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	first := giveSettings(t, o, testLicenceKey)
	hosts.err = errors.New("a second write")
	if again := giveSettings(t, o, testLicenceKey); again != first {
		t.Errorf("revisions %d and %d", first, again)
	}
}

// A host pack that is added with no licence gets the one of the settings before its work
// item, so that its first apply runs the step licence.
func TestAHostPackIsAddedWithTheLicenceOfTheSettings(t *testing.T) {
	o := packsOrchestrator(t, "apps.example.test")
	t.Cleanup(o.WaitForApplies)
	env := o.Envs["local"]
	env.Cloud = applayer.HostCloud
	o.Envs["local"] = env
	hosts := &fakeHostStore{values: map[string]string{}}
	o.HostInputs, o.InputSecrets = hosts, testSecrets{}
	o.HostSettings = keySettings(testLicenceKey)
	wi, err := o.AddPack(context.Background(), "local", "connect-vm", "alice")
	if err != nil {
		t.Fatal(err)
	}
	key := HostInputParameter("local", "connect-vm", "license-key")
	if wi.Kind != KindPackAdd || hosts.values[key] != testLicenceKey {
		t.Errorf("work item %+v, parameters %v", wi, hosts.values)
	}
}

func TestTheSettingsDoNotReplaceTheLicenceOfAPerson(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	if _, err := o.GiveInputs(context.Background(), sandbox.Name, "ledger",
		map[string]string{"license-file": encoded(testLicenceFile)}, "alice"); err != nil {
		t.Fatal(err)
	}
	o.HostSettings = keySettings(testLicenceKey)
	if err := o.GiveHostSettings(context.Background(), sandbox.Name); err != nil {
		t.Fatal(err)
	}
	if hosts.values[ledgerFile] != testLicenceFile || hosts.values[ledgerKey] != "" {
		t.Errorf("parameters = %v", hosts.values)
	}
}

func TestASettingThatIsNotValidIsAnErrorWithoutItsValue(t *testing.T) {
	o, _, hosts := hostOrchestrator(t)
	o.HostSettings = keySettings("TEST-KEY\nsecond-line")
	err := o.GiveHostSettings(context.Background(), sandbox.Name)
	if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "second-line") {
		t.Errorf("GiveHostSettings() = %v", err)
	}
	if len(hosts.values) != 0 {
		t.Errorf("parameters = %v", hosts.values)
	}
}
