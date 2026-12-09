package permtable_test

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/permtable"
)

var (
	awsDeclaration = regexp.MustCompile(`(?m)^(resource|data) "(aws_[a-z0-9_]+)"`)
	localModule    = regexp.MustCompile(`(?m)^\s*source\s*=\s*"(\.\.?/[^"]+)"`)
)

// noPermission are the AWS data sources that call no AWS API that needs a permission: the
// provider computes them, or sts:GetCallerIdentity answers them. data.aws_lb_hosted_zone_id
// comes from a table of the provider (elbv2/hosted_zone_id_data_source.go).
var noPermission = []string{"data.aws_iam_policy_document", "data.aws_partition",
	"data.aws_lb_hosted_zone_id",
	"data.aws_default_tags", "data.aws_caller_identity"}

// awsTypes collects the AWS resource and data source types of the configuration in dir and
// of the local modules that it calls.
func awsTypes(t *testing.T, dir string, found map[string]bool, seen map[string]bool) {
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
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range awsDeclaration.FindAllStringSubmatch(string(text), -1) {
			found[typeKey(match[1], match[2])] = true
		}
		for _, match := range localModule.FindAllStringSubmatch(string(text), -1) {
			awsTypes(t, filepath.Clean(filepath.Join(dir, match[1])), found, seen)
		}
	}
}

// typeKey names a type as the table does: aws_vpc for a resource, data.aws_vpc for a data
// source.
func typeKey(block, kind string) string {
	if block == "data" {
		return "data." + kind
	}
	return kind
}

// Each AWS resource type of a layer, with the modules that it calls, needs an entry in the
// table, so that a new resource type cannot skip the table.
func TestEachAWSResourceTypeOfALayerIsInTheTable(t *testing.T) {
	root := filepath.Join("..", "..")
	table, err := permtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, entry := range table.Entries {
		listed[entry.Layer+" "+entry.Resource] = true
	}
	for _, layer := range permtable.Layers {
		found := map[string]bool{}
		awsTypes(t, filepath.Join(root, "platform", "stacks", "aws", layer), found,
			map[string]bool{})
		for _, kind := range slices.Sorted(maps.Keys(found)) {
			if !slices.Contains(noPermission, kind) && !listed[layer+" "+kind] {
				t.Errorf("%s uses %s, which has no entry in %s", layer, kind, permtable.Path)
			}
		}
	}
}

// The rehearsal of a plan covers each AWS resource type of a layer: the table has an entry
// of the applier for the create, the update and the destroy of each one, so that the
// approval page does not say that a type was not rehearsed.
func TestTheRehearsalCoversEachAWSResourceTypeOfALayer(t *testing.T) {
	table, err := permtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	for _, layer := range permtable.Layers {
		found := map[string]bool{}
		awsTypes(t, filepath.Join("..", "..", "platform", "stacks", "aws", layer), found,
			map[string]bool{})
		for _, action := range []string{"create", "update", "destroy"} {
			if unchecked := uncheckedTypes(table, layer, action, found); len(unchecked) > 0 {
				t.Errorf("%s: no entry of the applier to %s %v", layer, action, unchecked)
			}
		}
	}
}

// uncheckedTypes returns the resource types among found that the rehearsal of an action of
// the layer cannot check.
func uncheckedTypes(table permtable.Table, layer, action string,
	found map[string]bool) []string {
	var changes []permtable.Change
	for _, kind := range slices.Sorted(maps.Keys(found)) {
		if !strings.HasPrefix(kind, "data.") {
			changes = append(changes, permtable.Change{Type: kind, Action: action})
		}
	}
	_, unchecked := table.ApplyEntries(layer, changes)
	return unchecked
}
