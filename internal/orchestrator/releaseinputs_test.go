package orchestrator

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// hubValues is the values file of JupyterHub in the platform repository.
const hubValues = "apps/jupyterhub/values/values.yaml"

// releaseInputsOrchestrator has JupyterHub installed on the local target with the revision 7
// of its inputs in the settings of this start, 40-platform applied with the revisions in
// applied (nil: a layer from before the output), 30-data and 50-app applied, and the
// platform code of release v1 imported on upstream and main.
func releaseInputsOrchestrator(t *testing.T, applied map[string]any) *Orchestrator {
	t.Helper()
	o := inputsOrchestrator(t, map[string]uint32{"jupyterhub": 7}, applied)
	if err := o.AddInstalledPack(InstalledPack{Env: "local", Name: "jupyterhub"}); err != nil {
		t.Fatal(err)
	}
	for _, layer := range []string{"30-data", AppLayer} {
		if err := store.SetLayerOutputs(o.DB, "local", layer, map[string]any{"from": layer},
			"then"); err != nil {
			t.Fatal(err)
		}
	}
	first := releaseFiles(map[string]string{hubValues: "hub: {}\n"})
	merge(t, o, "first", first)
	if update, found, err := o.ProposeRelease("local", "v1",
		platformTree(first)); err != nil || !found || !update.Merged {
		t.Fatalf("the first release: %+v, %v, %v", update, found, err)
	}
	return o
}

// releaseFiles returns the files of the local platform code of a release with the changes.
func releaseFiles(changes map[string]string) map[string]string {
	files := map[string]string{
		hubValues:                               "hub: {}\n",
		"platform/stacks/local/30-data/main.tf": "module \"data\" {}\n",
	}
	maps.Copy(files, changes)
	return files
}

// A release whose deploy files of JupyterHub read its shared password from the Secret
// jupyterhub-inputs, while 40-platform never wrote that value: the update plans 40-platform
// before 50-app, so the Secret exists when the hub starts with the new values (#382).
func TestAReleaseWithNewInputsOfAPackPlans40PlatformFirst(t *testing.T) {
	cases := map[string]map[string]any{
		"the pack has no revision in the output": {},
		"another revision in the output":         {"jupyterhub": float64(5)},
		"a layer from before the output":         nil,
	}
	for name, applied := range cases {
		o := releaseInputsOrchestrator(t, applied)
		update, found, err := o.ProposeRelease("local", "v2", platformTree(releaseFiles(
			map[string]string{hubValues: "hub: {secret: jupyterhub-inputs}\n"})))
		if err != nil || !found {
			t.Fatalf("%s: found %v, %v", name, found, err)
		}
		wi := update.WorkItem
		if !slices.Equal(wi.Layers, []string{pack.TargetsLayer, AppLayer}) {
			t.Errorf("%s: layers %v, want 40-platform before 50-app", name, wi.Layers)
		}
		why := "The inputs of JupyterHub changed since the last apply of 40-platform. The " +
			"new deploy files can read them from the Secret jupyterhub-inputs"
		if !strings.Contains(wi.Trigger, why) || !strings.Contains(update.Pull.Body, why) {
			t.Errorf("%s: the trigger does not say why it plans 40-platform:\n%s", name,
				wi.Trigger)
		}
		events := releaseEvents(t, o, "platform.update_proposed", "v2")
		if len(events) != 1 || !slices.Equal(anyStrings(events[0].Data["new_inputs"]),
			[]string{"jupyterhub"}) {
			t.Errorf("%s: platform.update_proposed events %+v", name, events)
		}
		// The update writes the new inputs, so the start opens no work item beside it.
		if other, found, err := o.ApplyNewInputs("local"); err != nil || found {
			t.Errorf("%s: a work item of new inputs beside the update: %+v, %v", name,
				other, err)
		}
	}
}

// A release plans 40-platform for new inputs only when the inputs changed and the release
// changes the application layer.
func TestAReleasePlans40PlatformOnlyForNewInputsOfTheAppLayer(t *testing.T) {
	o := releaseInputsOrchestrator(t, map[string]any{"jupyterhub": float64(7)})
	update, _, err := o.ProposeRelease("local", "v2", platformTree(releaseFiles(
		map[string]string{hubValues: "hub: {secret: jupyterhub-inputs}\n"})))
	if err != nil || !slices.Equal(update.WorkItem.Layers, []string{AppLayer}) ||
		strings.Contains(update.WorkItem.Trigger, "The inputs of") {
		t.Errorf("the applied inputs: layers %v, %v", update.WorkItem.Layers, err)
	}

	o = releaseInputsOrchestrator(t, map[string]any{})
	update, _, err = o.ProposeRelease("local", "v2", platformTree(releaseFiles(
		map[string]string{"platform/stacks/local/30-data/main.tf": "module \"data\" { v = 2 }\n"})))
	if err != nil || !slices.Equal(update.WorkItem.Layers, []string{"30-data"}) {
		t.Errorf("a release without the application layer: layers %v, %v",
			update.WorkItem.Layers, err)
	}
	// That update does not change 40-platform or 50-app, so the work item of the new inputs
	// opens beside it.
	if wi, found, err := o.ApplyNewInputs("local"); err != nil || !found ||
		!slices.Equal(wi.Packs, []string{"jupyterhub"}) {
		t.Errorf("ApplyNewInputs() = %+v, %t, %v", wi, found, err)
	}
}

// anyStrings returns the strings of a list in the data of an audit event.
func anyStrings(value any) []string {
	list, _ := value.([]any)
	texts := []string{}
	for _, item := range list {
		text, _ := item.(string)
		texts = append(texts, text)
	}
	return texts
}
