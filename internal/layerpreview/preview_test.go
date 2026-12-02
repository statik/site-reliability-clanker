package layerpreview_test

import (
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/layerpreview"
	"github.com/statik/site-reliability-clanker/internal/price"
)

// exampleInputs are variables of a job of the example layer. terraform.tfvars sets
// node_size too and wins. zones has a map type, so the preview does not read its text.
var exampleInputs = map[string]string{"TF_VAR_node_size": "m5.large",
	"TF_VAR_log_buckets": "4", "TF_VAR_zones": `{"a": "eu-west-1a"}`}

func weekly(hourly float64, units int) float64 {
	return hourly * float64(units) * price.HoursEachWeek
}

func TestTheExampleLayerListsItsResourcesWithTheirModulesCountsAndPrices(t *testing.T) {
	got, err := layerpreview.Layer(os.DirFS("testdata"), "stacks/example/20-cluster",
		exampleInputs)
	if err != nil {
		t.Fatal(err)
	}
	perZone := "module.per_zone: The number of instances depends on for_each = var.zones"
	want := []layerpreview.Resource{
		{Address: "aws_eks_cluster.this", Type: "aws_eks_cluster", Size: price.EKSCluster,
			WeeklyUSD: weekly(0.10, 1)},
		{Address: "aws_s3_bucket.logs", Type: "aws_s3_bucket",
			Note: "4 instances (count = var.log_buckets)"},
		{Address: "aws_iam_role.from_local", Type: "aws_iam_role",
			Note: "The number of instances depends on for_each = local.roles"},
		{Address: "aws_iam_role.from_literal", Type: "aws_iam_role",
			Note: "3 instances (for_each = { first = 1, second = 2, third = 3 })"},
		{Address: "module.nodes.aws_eks_node_group.this", Type: "aws_eks_node_group",
			Size: "3 × t4g.medium", WeeklyUSD: weekly(0.0336, 3)},
		{Address: "module.nodes.aws_db_instance.this", Type: "aws_db_instance",
			Note: "1 instance (count = var.database ? 1 : 0)", Size: "db.t4g.micro",
			WeeklyUSD: weekly(0.016, 1)},
		{Address: "module.nodes.aws_launch_template.nodes", Type: "aws_launch_template"},
		{Address: "module.per_zone.aws_eks_node_group.this", Type: "aws_eks_node_group",
			Note: perZone},
		{Address: "module.per_zone.aws_db_instance.this", Type: "aws_db_instance",
			Note: perZone + "; 1 instance (count = var.database ? 1 : 0)"},
		{Address: "module.per_zone.aws_launch_template.nodes", Type: "aws_launch_template",
			Note: perZone},
		{Address: "module.pair.aws_eks_node_group.this", Type: "aws_eks_node_group",
			Note: "module.pair: 2 instances (count = 2)", Size: "2 × t4g.medium",
			WeeklyUSD: weekly(0.0336, 2)},
		{Address: "module.pair.aws_db_instance.this", Type: "aws_db_instance",
			Note: "module.pair: 2 instances (count = 2); 0 instances (count = var.database ? 1 : 0)"},
		{Address: "module.pair.aws_launch_template.nodes", Type: "aws_launch_template",
			Note: "module.pair: 2 instances (count = 2)"},
		{Address: "module.unknown_size.aws_eks_node_group.this", Type: "aws_eks_node_group"},
		{Address: "module.unknown_size.aws_db_instance.this", Type: "aws_db_instance",
			Note: "0 instances (count = var.database ? 1 : 0)"},
		{Address: "module.unknown_size.aws_launch_template.nodes", Type: "aws_launch_template"},
		{Address: "module.registry", Type: "module", Note: "Its source example/registry/aws " +
			"is outside the repository, so its resources are not listed"},
	}
	if len(got.Resources) != len(want) {
		t.Fatalf("%d resources, want %d: %+v", len(got.Resources), len(want), got.Resources)
	}
	for i, resource := range got.Resources {
		if !sameResource(resource, want[i]) {
			t.Errorf("resource %d = %+v, want %+v", i, resource, want[i])
		}
	}
	total := weekly(0.10, 1) + weekly(0.0336, 3) + weekly(0.016, 1) + weekly(0.0336, 2)
	if math.Abs(got.WeeklyUSD-total) > 1e-9 {
		t.Errorf("%.4f USD a week, want %.4f", got.WeeklyUSD, total)
	}
	summary := []string{got.Layer, got.PriceRegion, got.PricesChecked}
	if want := []string{"20-cluster", price.AWS.Region, price.AWS.Checked}; !slices.Equal(summary,
		want) {
		t.Errorf("layer and price list = %q, want %q", summary, want)
	}
}

func sameResource(got, want layerpreview.Resource) bool {
	return got.Address == want.Address && got.Type == want.Type && got.Note == want.Note &&
		got.Size == want.Size && math.Abs(got.WeeklyUSD-want.WeeklyUSD) < 1e-9
}

// wantPrice checks the size and the weekly price of the resource at the address.
func wantPrice(t *testing.T, preview layerpreview.Preview, address, size string,
	weeklyUSD float64) {
	t.Helper()
	got := find(t, preview, address)
	if got.Size != size || math.Abs(got.WeeklyUSD-weeklyUSD) > 1e-9 {
		t.Errorf("%s: %q for %.4f USD, want %q for %.4f USD", address, got.Size, got.WeeklyUSD,
			size, weeklyUSD)
	}
}

func find(t *testing.T, preview layerpreview.Preview, address string) layerpreview.Resource {
	t.Helper()
	for _, resource := range preview.Resources {
		if resource.Address == address {
			return resource
		}
	}
	t.Fatalf("no resource %s in %+v", address, preview.Resources)
	return layerpreview.Resource{}
}

func TestAVariableOfTheJobCountsWhenTerraformTFVarsDoesNotSetIt(t *testing.T) {
	inputs := map[string]string{"TF_VAR_log_buckets": "5"}
	got, err := layerpreview.Layer(os.DirFS("testdata"), "stacks/example/20-cluster", inputs)
	if err != nil {
		t.Fatal(err)
	}
	want := "5 instances (count = var.log_buckets)"
	if note := find(t, got, "aws_s3_bucket.logs").Note; note != want {
		t.Errorf("note = %q, want %q from TF_VAR_log_buckets", note, want)
	}
	without, err := layerpreview.Layer(os.DirFS("testdata"), "stacks/example/20-cluster", nil)
	if err != nil {
		t.Fatal(err)
	}
	want = "2 instances (count = var.log_buckets)"
	if note := find(t, without, "aws_s3_bucket.logs").Note; note != want {
		t.Errorf("note = %q, want %q from the default", note, want)
	}
}

// coreInputs are the variables that the core gives a job of a layer on AWS. The values of
// the account are examples, and the preview must not show them.
var coreInputs = map[string]string{"TF_VAR_env_name": "aws-sandbox",
	"TF_VAR_state_location": "clanker-example-state", "TF_VAR_region": "eu-west-1",
	"TF_VAR_existing_network_id":         "vpc-0a1b2c3d4e5f60718",
	"TF_VAR_existing_private_subnet_ids": `["subnet-0a1b2c3d4e5f60718"]`,
	"TF_VAR_required_tags":               `{"team": "example-tag-value-4711"}`,
	"TF_VAR_operator_principal_arn":      "arn:aws:iam::111122223333:role/example-operator",
	"TF_VAR_image_registry":              "111122223333.dkr.ecr.eu-west-1.amazonaws.com"}

func awsLayer(t *testing.T, layer string) layerpreview.Preview {
	t.Helper()
	got, err := layerpreview.Layer(os.DirFS("../.."), "platform/stacks/aws/"+layer, coreInputs)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestTheClusterLayerOfAWSPricesItsControlPlaneAndItsNodes(t *testing.T) {
	got := awsLayer(t, "20-cluster")
	wantPrice(t, got, "module.cluster.aws_eks_node_group.default", "2 × t4g.medium",
		weekly(0.0336, 2))
	wantPrice(t, got, "module.cluster.aws_eks_cluster.this", price.EKSCluster, weekly(0.10, 1))
	wantPrice(t, got, "module.cluster.aws_launch_template.node", "", 0)
	rule := find(t, got, "aws_vpc_security_group_ingress_rule.api_from_network")
	if !strings.HasPrefix(rule.Note, "The number of instances depends on for_each = toset(") {
		t.Errorf("rule = %+v, want a note on its for_each", rule)
	}
}

func TestThePreviewShowsNoValueOfTheInputs(t *testing.T) {
	text, err := json.Marshal(awsLayer(t, "20-cluster"))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"example-tag-value-4711", "vpc-0a1b2c3d4e5f60718",
		"111122223333", "subnet-0a1b2c3d4e5f60718"} {
		if strings.Contains(string(text), value) {
			t.Errorf("the preview shows the input value %s: %s", value, text)
		}
	}
}

func TestTheDataLayerOfAWSPricesItsDatabase(t *testing.T) {
	got := awsLayer(t, "30-data")
	wantPrice(t, got, "module.postgres.aws_db_instance.this", "db.t4g.micro", weekly(0.016, 1))
	wantPrice(t, got, "module.shared_fs.aws_efs_file_system.this", "", 0)
}

func TestEveryLayerOfThisRepositoryHasAPreview(t *testing.T) {
	files := os.DirFS("../..")
	mains, err := fs.Glob(files, "platform/stacks/*/*/main.tf")
	if err != nil || len(mains) < 20 {
		t.Fatalf("%d layers, %v; want the layers of every cloud", len(mains), err)
	}
	for _, main := range mains {
		got, err := layerpreview.Layer(files, path.Dir(main), coreInputs)
		if err != nil || len(got.Resources) == 0 {
			t.Errorf("%s: %d resources, %v", path.Dir(main), len(got.Resources), err)
		}
	}
}

func TestAConfigurationThatCannotBeReadIsAnError(t *testing.T) {
	cases := map[string]struct {
		files fstest.MapFS
		want  string
	}{
		"no directory": {fstest.MapFS{"README.md": {Data: []byte("x")}},
			"read the configuration in layer"},
		"no file": {fstest.MapFS{"layer/notes.txt": {Data: []byte("x")}},
			"layer has no .tf file"},
		"bad syntax": {fstest.MapFS{"layer/main.tf": {Data: []byte(`resource "a" "b" {`)}},
			"parse layer/main.tf"},
		"no module": {fstest.MapFS{"layer/main.tf": {Data: []byte(
			"module \"gone\" {\n  source = \"../gone\"\n}\n")}},
			"module.gone: read the configuration in gone"},
		"source that is not literal": {fstest.MapFS{"layer/main.tf": {Data: []byte(
			"module \"m\" {\n  source = var.where\n}\n")}},
			"the source of a module call must be a literal string"},
	}
	for name, c := range cases {
		_, err := layerpreview.Layer(c.files, "layer", nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", name, err, c.want)
		}
	}
}

func TestAModuleThatCallsItselfStops(t *testing.T) {
	files := fstest.MapFS{"layer/main.tf": {Data: []byte(
		"module \"again\" {\n  source = \"./\"\n}\n")}}
	_, err := layerpreview.Layer(files, "layer", nil)
	if err == nil || !strings.Contains(err.Error(), "nested module calls") {
		t.Errorf("error %v, want the bound of nested module calls", err)
	}
}

// nodeGroup is a node group with two nodes of the instance types and the extra lines.
func nodeGroup(types, extra string) string {
	return "resource \"aws_eks_node_group\" \"n\" {\n  instance_types = " + types + "\n" +
		extra + "\n  scaling_config {\n    desired_size = 2\n  }\n}\n"
}

func TestOnlyAResourceWhoseSizeTheInputsFixHasAPrice(t *testing.T) {
	medium := `["t4g.medium"]`
	cases := map[string]struct {
		config string
		size   string
	}{
		"standard support": {"resource \"aws_eks_cluster\" \"c\" {\n  upgrade_policy {\n" +
			"    support_type = \"STANDARD\"\n  }\n}\n", price.EKSCluster},
		"extended support": {"resource \"aws_eks_cluster\" \"c\" {\n  upgrade_policy {\n" +
			"    support_type = \"EXTENDED\"\n  }\n}\n", ""},
		"no upgrade policy":  {"resource \"aws_eks_cluster\" \"c\" {}\n", ""},
		"on-demand nodes":    {nodeGroup(medium, `capacity_type = "ON_DEMAND"`), "2 × t4g.medium"},
		"nodes by default":   {nodeGroup(medium, ""), "2 × t4g.medium"},
		"spot nodes":         {nodeGroup(medium, `capacity_type = "SPOT"`), ""},
		"two instance types": {nodeGroup(`["t4g.medium", "t4g.large"]`, ""), ""},
		"unknown node type":  {nodeGroup(`["x9.metal"]`, ""), ""},
		"type from a local":  {nodeGroup("[local.size]", ""), ""},
		"single-zone database": {"resource \"aws_db_instance\" \"d\" {\n  engine = \"postgres\"\n" +
			"  instance_class = \"db.t4g.micro\"\n}\n", "db.t4g.micro"},
		"multi-zone database": {"resource \"aws_db_instance\" \"d\" {\n  engine = \"postgres\"\n" +
			"  instance_class = \"db.t4g.micro\"\n  multi_az = true\n}\n", ""},
		"other engine": {"resource \"aws_db_instance\" \"d\" {\n  engine = \"mysql\"\n" +
			"  instance_class = \"db.t4g.micro\"\n}\n", ""},
		"unpriced type": {"resource \"aws_instance\" \"i\" {\n  instance_type = \"t4g.medium\"\n}\n",
			""},
	}
	for name, c := range cases {
		files := fstest.MapFS{"layer/main.tf": {Data: []byte(c.config)}}
		got, err := layerpreview.Layer(files, "layer", nil)
		if err != nil || len(got.Resources) != 1 {
			t.Errorf("%s: %+v, %v", name, got, err)
			continue
		}
		resource := got.Resources[0]
		if resource.Size != c.size || (c.size == "") != (resource.WeeklyUSD == 0) {
			t.Errorf("%s: size %q and %.4f USD, want size %q", name, resource.Size,
				resource.WeeklyUSD, c.size)
		}
	}
}

func TestAnOverrideFileDeclaresNoResource(t *testing.T) {
	bucket := []byte("resource \"aws_s3_bucket\" \"b\" {}\n")
	files := fstest.MapFS{"layer/main.tf": {Data: bucket}, "layer/override.tf": {Data: bucket},
		"layer/b_override.tf": {Data: bucket}}
	got, err := layerpreview.Layer(files, "layer", nil)
	if err != nil || len(got.Resources) != 1 {
		t.Errorf("preview = %+v, %v; want the one bucket of main.tf", got, err)
	}
}
