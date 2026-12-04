package orchestrator

import (
	"context"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/layerpreview"
)

// isConfiguration reports whether a file of this repository is OpenTofu configuration.
func isConfiguration(name string) bool {
	return !strings.Contains(name, "/.terraform/") &&
		(strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tfvars"))
}

// commitPlatform puts the OpenTofu files of platform/ of this repository on the main
// branch of the platform repository.
func commitPlatform(t *testing.T, o *Orchestrator) {
	t.Helper()
	source := os.DirFS("../..")
	files := map[string]string{}
	err := fs.WalkDir(source, "platform", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !isConfiguration(name) {
			return err
		}
		content, err := fs.ReadFile(source, name)
		files[name] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	head, err := o.Forge.Head(PlatformRepo, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Base: head, Author: "test", Message: "Add the platform", Files: files}); err != nil {
		t.Fatal(err)
	}
}

func previewedLayers(previews []layerpreview.Preview) string {
	layers := []string{}
	for _, preview := range previews {
		layers = append(layers, preview.Layer)
	}
	return strings.Join(layers, ",")
}

// planPreviews plans a new work item for the layers, which must then wait for approval,
// and returns it with its previews.
func planPreviews(t *testing.T, o *Orchestrator, layers []string) (WorkItem,
	[]layerpreview.Preview) {
	t.Helper()
	wi, err := planNew(t, o, sandbox.Name, layers)
	if err != nil || wi.State != StateAwaitingApproval {
		t.Fatalf("state %s, %v; want %s", wi.State, err, StateAwaitingApproval)
	}
	previews, err := o.Previews(wi.ID)
	if err != nil {
		t.Fatal(err)
	}
	return wi, previews
}

// nodeSizes returns the sizes of the node groups of a preview.
func nodeSizes(preview layerpreview.Preview) string {
	sizes := []string{}
	for _, resource := range preview.Resources {
		if resource.Type == "aws_eks_node_group" {
			sizes = append(sizes, resource.Size)
		}
	}
	return strings.Join(sizes, ",")
}

func TestTheLayersPlannedAtApplyTimeGetAPreviewWithTheInputsOfTheEnvironment(t *testing.T) {
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	commitPlatform(t, o)
	wi, previews := planPreviews(t, o, sandbox.BlankSlateLayers())
	if got := previewedLayers(previews); got != "20-cluster,30-data,40-platform,50-app" {
		t.Fatalf("previews of %s, want the four layers above 10-network", got)
	}
	for _, preview := range previews {
		if preview.Error != "" || len(preview.Resources) == 0 {
			t.Errorf("%s: error %q and %d resources", preview.Layer, preview.Error,
				len(preview.Resources))
		}
	}
	if sizes := nodeSizes(previews[0]); sizes != "2 × t4g.medium" || previews[0].WeeklyUSD <= 0 {
		t.Errorf("20-cluster: nodes %s and %.2f USD a week, want 2 × t4g.medium and a price",
			sizes, previews[0].WeeklyUSD)
	}
	if failed := eventsOf(t, o, wi.ID)["preview.failed"]; len(failed) != 0 {
		t.Errorf("preview.failed events: %+v", failed)
	}
}

func TestALayerWithoutConfigurationGetsAPreviewWithTheErrorAndThePlanGoesOn(t *testing.T) {
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	wi, previews := planPreviews(t, o, []string{"10-network", "20-cluster"})
	want := "read the configuration in platform/stacks/aws/20-cluster"
	if len(previews) != 1 || !strings.Contains(previews[0].Error, want) {
		t.Fatalf("previews = %+v, want one of 20-cluster with the error %q", previews, want)
	}
	if len(previews[0].Resources) != 0 {
		t.Errorf("resources = %+v, want none", previews[0].Resources)
	}
	failed := eventsOf(t, o, wi.ID)["preview.failed"]
	if len(failed) != 1 || failed[0].Layer != "20-cluster" {
		t.Errorf("preview.failed events = %+v, want one of 20-cluster", failed)
	}
}

func TestANewPlanReplacesThePreviewsOfTheLastPlan(t *testing.T) {
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	wi, _ := planPreviews(t, o, []string{"10-network", "20-cluster"})
	if err := o.previewLayers(context.Background(), wi, []string{"30-data"}); err != nil {
		t.Fatal(err)
	}
	previews, err := o.Previews(wi.ID)
	if err != nil || previewedLayers(previews) != "30-data" {
		t.Errorf("previews of %s, %v; want only 30-data", previewedLayers(previews), err)
	}
	if err := o.previewLayers(context.Background(), wi, nil); err != nil {
		t.Fatal(err)
	}
	if previews, err := o.Previews(wi.ID); err != nil || len(previews) != 0 {
		t.Errorf("previews = %+v, %v; want none", previews, err)
	}
}
