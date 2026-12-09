package orchestrator

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// noPacks is an orchestrator with no catalog, for the scope of a plan of packs that are not
// host packs.
var noPacks = &Orchestrator{}

// inputsOrchestrator has the example pack and Posit Connect installed, the revisions of the
// inputs of this start, and 40-platform applied with the revisions of its last apply.
func inputsOrchestrator(t *testing.T, now map[string]uint32, applied map[string]any) *Orchestrator {
	t.Helper()
	o := packsOrchestrator(t, "apps.example.test")
	if err := o.AddInstalledPack(InstalledPack{Env: "local", Name: "connect"}); err != nil {
		t.Fatal(err)
	}
	o.InputRevisions = now
	outputs := map[string]any{"app_domain": "apps.example.test", "targets": map[string]any{
		"paperboat": map[string]any{"application": "paperboat", "data": "clanker-data"},
		"connect":   map[string]any{"application": "connect", "data": "clanker-data"}}}
	if applied != nil {
		outputs[inputsOutput] = applied
	}
	if err := store.SetLayerOutputs(o.DB, "local", pack.TargetsLayer, outputs,
		"then"); err != nil {
		t.Fatal(err)
	}
	return o
}

// A renewed licence of Connect has another revision than the last apply of 40-platform: the
// core opens one work item that applies the layer for Connect.
func TestANewLicenceOpensTheWorkItemThatAppliesIt(t *testing.T) {
	o := inputsOrchestrator(t, map[string]uint32{"connect": 7},
		map[string]any{"connect": float64(5)})
	wi, found, err := o.ApplyNewInputs("local")
	if err != nil || !found {
		t.Fatalf("ApplyNewInputs() = %+v, %t, %v", wi, found, err)
	}
	if wi.Kind != KindPackInputs ||
		!slices.Equal(wi.Layers, []string{pack.TargetsLayer, AppLayer}) ||
		!slices.Equal(wi.Packs, []string{"connect"}) ||
		wi.Title != "Apply the new inputs of Posit Connect" || wi.State != StateDetected {
		t.Errorf("work item = %+v", wi)
	}
	// The next start, while that work item is open, opens no second one.
	if again, found, err := o.ApplyNewInputs("local"); err != nil || found {
		t.Errorf("a second work item: %+v, %t, %v", again, found, err)
	}
}

func TestNoWorkItemWhenTheInputsAreTheAppliedOnes(t *testing.T) {
	cases := map[string]struct {
		now     map[string]uint32
		applied map[string]any
	}{
		"the same revision":                {map[string]uint32{"connect": 7}, map[string]any{"connect": float64(7)}},
		"no output of a layer from before": {map[string]uint32{"connect": 7}, nil},
		"a pack without inputs":            {map[string]uint32{}, map[string]any{}},
		"a pack that is not installed":     {map[string]uint32{"coder": 3}, map[string]any{}},
	}
	for name, tc := range cases {
		o := inputsOrchestrator(t, tc.now, tc.applied)
		if wi, found, err := o.ApplyNewInputs("local"); err != nil || found {
			t.Errorf("%s: %+v, %t, %v", name, wi, found, err)
		}
	}
}

// The first inputs of an installed pack, such as the generated password of a pack version
// that brings one, are new inputs too.
func TestTheFirstInputsOfAnInstalledPackAreNew(t *testing.T) {
	o := inputsOrchestrator(t, map[string]uint32{"connect": 7}, map[string]any{})
	if _, found, err := o.ApplyNewInputs("local"); err != nil || !found {
		t.Errorf("ApplyNewInputs() = %t, %v", found, err)
	}
}

// A work item of new inputs that failed runs again for the same packs, so its plan keeps its
// scope and its apply restarts them.
func TestNewInputsRunAgainForTheSamePacks(t *testing.T) {
	o := inputsOrchestrator(t, map[string]uint32{"connect": 7},
		map[string]any{"connect": float64(5)})
	wi, _, err := o.ApplyNewInputs("local")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.setState(&wi, StateFailed, "runner", "the apply of 50-app failed"); err != nil {
		t.Fatal(err)
	}
	again, err := o.RunAgain(wi.ID, User{Name: "alice", Display: "Alice", Role: "approver"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Kind != KindPackInputs || !slices.Equal(again.Packs, []string{"connect"}) ||
		!slices.Equal(again.Layers, wi.Layers) {
		t.Errorf("run again = %+v", again)
	}
}

// An open work item that changes 40-platform applies the new inputs too, so the core opens
// none beside it.
func TestNoWorkItemBesideOpenWorkOn40Platform(t *testing.T) {
	o := inputsOrchestrator(t, map[string]uint32{"connect": 7},
		map[string]any{"connect": float64(5)})
	if _, err := o.Create(NewWorkItem{Title: "Patch the gateway", Kind: "change", Env: "local",
		Layers: []string{pack.TargetsLayer}, Actor: "alice"}); err != nil {
		t.Fatal(err)
	}
	if wi, found, err := o.ApplyNewInputs("local"); err != nil || found {
		t.Errorf("ApplyNewInputs() = %+v, %t, %v", wi, found, err)
	}
}

// The plan of new inputs may change the Secret <name>-inputs of its packs and nothing else
// of 40-platform.
func TestThePlanOfNewInputsChangesOnlyTheirSecrets(t *testing.T) {
	wi := WorkItem{Kind: KindPackInputs, Packs: []string{"connect"}}
	change := func(address string) planfacts.Facts {
		return planfacts.Facts{Resources: []planfacts.ResourceChange{{Address: address,
			Action: "update"}}}
	}
	if err := noPacks.checkScope(wi, pack.TargetsLayer, change(
		`module.platform.module.pack["connect"].kubernetes_secret_v1.inputs[0]`)); err != nil {
		t.Errorf("the Secret of the inputs: %v", err)
	}
	for _, address := range []string{
		`module.platform.module.pack["paperboat"].kubernetes_secret_v1.inputs[0]`,
		`module.platform.module.pack["connect"].kubernetes_namespace_v1.app`,
		"module.platform.helm_release.gateway",
	} {
		if err := noPacks.checkScope(wi, pack.TargetsLayer, change(address)); !errors.Is(err,
			errOutsideScope) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// The apply of new inputs holds the lock of the environment while it runs the restart under
// its standing approval. The run must not wait for that lock.
func TestARestartUnderAStandingApprovalRunsWhileTheApplyHoldsTheLock(t *testing.T) {
	o := inputsOrchestrator(t, nil, nil)
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('carol', 'Carol', 'admin', 'carol@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := o.SignStandingApproval("paperboat", "restart-component", "carol"); err != nil {
		t.Fatal(err)
	}
	unlock := o.lockEnv("local")
	defer unlock()
	done := make(chan struct{})
	go func() {
		o.restartForInputs(context.Background(), WorkItem{ID: "WI-0042", Env: "local",
			Kind: KindPackInputs, Packs: []string{"paperboat"}})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the restart waits for the lock that the apply holds")
	}
	items, err := o.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Kind != "runbook:paperboat/restart-component" || Active(items[0].State) {
		t.Errorf("the run did not end: %+v", items)
	}
}

// After the apply of new inputs, the incident runbook of the pack restarts the component
// that reads them. Without a standing approval the run waits for a decision.
func TestTheAppliedNewInputsAskForTheRestartOfTheirPack(t *testing.T) {
	o := inputsOrchestrator(t, nil, nil)
	o.restartForInputs(context.Background(), WorkItem{ID: "WI-0042", Env: "local",
		Kind: KindPackInputs, Packs: []string{"paperboat"}})
	items, err := o.List()
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(items, func(wi WorkItem) bool {
		return wi.Kind == "runbook:paperboat/restart-component"
	})
	if index < 0 {
		t.Fatalf("no run of restart-component: %+v", items)
	}
	run := items[index]
	if run.Title != "Restart api of Paperboat to read its new inputs" ||
		run.State != StateAwaitingApproval {
		t.Errorf("run = %+v", run)
	}
}

// A host pack gets no restart after 40-platform: that layer does not bring its inputs to its
// host. A pack without an incident runbook gets none either.
func TestNewInputsRestartNoHostPackAndNoPackWithoutARunbook(t *testing.T) {
	o := inputsOrchestrator(t, nil, nil)
	// The example pack has the runbook restart-component, which its run of new inputs asks
	// for as a Helm pack; as a host pack it gets none.
	host := o.Catalog["paperboat"]
	host.Pack.Deploy.Kind = pack.DeployHost
	o.Catalog["paperboat"] = host
	quiet := packtest.Host(t)
	quiet.Name, quiet.Deploy.Kind = "quiet", pack.DeployHelm
	o.Catalog[quiet.Name] = CatalogPack{Pack: quiet, Origin: "built in"}
	o.restartForInputs(context.Background(), WorkItem{ID: "WI-0042", Env: "local",
		Kind: KindPackInputs, Packs: []string{"paperboat", "quiet"}})
	if items, err := o.List(); err != nil || len(items) != 0 {
		t.Errorf("a restart of a host pack or of a pack without a runbook: %+v, %v", items, err)
	}
}

// The restart comes after the apply of 40-platform of new inputs, before the application
// layer, and after no other layer or kind of work item.
func TestTheRestartFollowsOnly40PlatformOfNewInputs(t *testing.T) {
	o := inputsOrchestrator(t, nil, nil)
	inputs := WorkItem{ID: "WI-0042", Env: "local", Kind: KindPackInputs,
		Packs: []string{"paperboat"}}
	change := WorkItem{ID: "WI-0043", Env: "local", Kind: "change", Packs: []string{"paperboat"}}
	for _, step := range []struct {
		wi    WorkItem
		layer string
	}{{inputs, AppLayer}, {change, pack.TargetsLayer}} {
		if err := o.afterLayer(context.Background(), step.wi, step.layer); err != nil {
			t.Fatal(err)
		}
	}
	if items, err := o.List(); err != nil || len(items) != 0 {
		t.Fatalf("a restart after another layer or kind: %+v, %v", items, err)
	}
	if err := o.afterLayer(context.Background(), inputs, pack.TargetsLayer); err != nil {
		t.Fatal(err)
	}
	if items, err := o.List(); err != nil || len(items) != 1 ||
		items[0].Kind != "runbook:paperboat/restart-component" {
		t.Errorf("no restart after 40-platform of new inputs: %+v, %v", items, err)
	}
}
