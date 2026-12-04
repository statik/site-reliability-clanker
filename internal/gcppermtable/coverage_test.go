package gcppermtable_test

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

const repositoryTable = "../../" + gcppermtable.Path

var (
	declaration = regexp.MustCompile(
		`(?m)^(resource|data) "((google|kubernetes|helm)_[a-z0-9_]+|terraform_remote_state)"`)
	localModule   = regexp.MustCompile(`(?m)^\s*source\s*=\s*"(\.\.?/[^"]+)"`)
	providerBlock = regexp.MustCompile(`(?m)^provider "(kubernetes|helm)"`)
	gcsBackend    = regexp.MustCompile(`(?m)^\s*backend "gcs"`)
)

// noPermission are the types that call no Google API that needs a permission:
// google_client_config returns the token of the provider.
var noPermission = []string{"data.google_client_config"}

// pseudoResources are the entries that name no resource type of a layer.
var pseudoResources = []string{"gcs backend", "kubernetes provider", "helm provider",
	"clanker claim release"}

// layerTypes collects the resource and data source types of the configuration in dir and of
// the local modules that it calls, and the gcs backend and the providers that need an entry.
func layerTypes(t *testing.T, dir string, found, seen map[string]bool) {
	t.Helper()
	if seen[dir] {
		return
	}
	seen[dir] = true
	files, err := filepath.Glob(filepath.Join(dir, "*.tf"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no configuration in %s: %v", dir, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, module := range scanTypes(string(data), found) {
			layerTypes(t, filepath.Clean(filepath.Join(dir, module)), found, seen)
		}
	}
}

// scanTypes adds the types of a file of configuration to found and returns the sources of
// the local modules that it calls.
func scanTypes(text string, found map[string]bool) []string {
	for _, match := range declaration.FindAllStringSubmatch(text, -1) {
		found[typeKey(match[1], match[2])] = true
	}
	for _, match := range providerBlock.FindAllStringSubmatch(text, -1) {
		found[match[1]+" provider"] = true
	}
	if gcsBackend.MatchString(text) {
		found["gcs backend"] = true
	}
	var modules []string
	for _, match := range localModule.FindAllStringSubmatch(text, -1) {
		modules = append(modules, match[1])
	}
	return modules
}

// typeKey names a type as the table does: google_compute_network for a resource, and
// data.google_compute_zones for a data source. terraform_remote_state has its own name.
func typeKey(block, kind string) string {
	if block == "data" && kind != "terraform_remote_state" {
		return "data." + kind
	}
	return kind
}

func gcpLayers() []string {
	return append([]string{"00-bootstrap"}, gcppermtable.AgentLayers...)
}

func typesOf(t *testing.T, layer string) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	layerTypes(t, filepath.Join("..", "..", "platform", "stacks", "gcp", layer), found,
		map[string]bool{})
	return found
}

// Each resource type of a GCP layer, with the modules that it calls, needs an entry in the
// table, so that a new resource type cannot skip the table.
func TestEachResourceTypeOfAGCPLayerIsInTheTable(t *testing.T) {
	table, err := gcppermtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, entry := range table.Entries {
		listed[entry.Layer+" "+entry.Resource] = true
	}
	for _, layer := range gcpLayers() {
		found := typesOf(t, layer)
		if len(found) == 0 {
			t.Fatalf("%s has no resource type: the scan is broken", layer)
		}
		for _, kind := range slices.Sorted(maps.Keys(found)) {
			if !slices.Contains(noPermission, kind) && !listed[layer+" "+kind] {
				t.Errorf("%s uses %s, which has no entry in %s", layer, kind, gcppermtable.Path)
			}
		}
	}
}

// An entry names a resource type that its layer uses, so that the table does not keep the
// needs of a resource that is gone.
func TestEachEntryNamesAResourceTypeOfItsLayer(t *testing.T) {
	table, err := gcppermtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]map[string]bool{}
	for _, layer := range gcpLayers() {
		types[layer] = typesOf(t, layer)
	}
	for i, entry := range table.Entries {
		if entry.Layer == "home" || slices.Contains(pseudoResources, entry.Resource) {
			continue
		}
		if !types[entry.Layer][entry.Resource] {
			t.Errorf("entry %d names %s, which %s does not use", i+1, entry.Resource,
				entry.Layer)
		}
	}
}

// The applier of each agent layer has an entry for the create, the update and the delete of
// each resource type of the layer, and the planner one for its read.
func TestEachResourceTypeHasTheCallsOfItsPhases(t *testing.T) {
	table, err := gcppermtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	covered := coveredCalls(table)
	for _, layer := range gcppermtable.AgentLayers {
		for kind := range typesOf(t, layer) {
			if !isManaged(kind) {
				continue
			}
			for _, call := range []string{"applier-" + layer + " create",
				"applier-" + layer + " update", "applier-" + layer + " delete", "planner read"} {
				if !covered[layer+" "+kind+" "+call] {
					t.Errorf("%s %s: no entry of %s", layer, kind, call)
				}
			}
		}
	}
}

// coveredCalls returns "<layer> <resource> <identity> <phase>" for each call of the table.
func coveredCalls(table gcppermtable.Table) map[string]bool {
	covered := map[string]bool{}
	for _, entry := range table.Entries {
		for _, identity := range entry.Identities() {
			for _, phase := range entry.Phases {
				covered[entry.Layer+" "+entry.Resource+" "+identity+" "+phase] = true
			}
		}
	}
	return covered
}

// isManaged tells a resource type that OpenTofu creates, reads, updates and deletes.
func isManaged(kind string) bool {
	return regexp.MustCompile(`^(google|kubernetes|helm)_`).MatchString(kind)
}
