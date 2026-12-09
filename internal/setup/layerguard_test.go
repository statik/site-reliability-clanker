package setup

import (
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// owned is the state of a resource that carries the tag of the environment prod-1.
func owned(id string) string {
	return `{"id":"` + id + `","tags_all":{"clanker_env":"prod-1","team":"x"}}`
}

// The removal of an environment deletes resources with the tag, the parts of them, and the
// objects in the cluster.
func TestTheLayerGuardPassesTheRemovalOfTheEnvironment(t *testing.T) {
	plan := planOf(
		changeOf("aws_iam_role.node", `["delete"]`, owned("clanker-prod-1-node")),
		changeOf("aws_iam_role_policy_attachment.node", `["delete"]`,
			`{"id":"x","role":"clanker-prod-1-node","policy_arn":"arn:aws:iam::aws:policy/P"}`),
		changeOf("aws_iam_role_policy.host", `["delete"]`,
			`{"id":"clanker-prod-1-node:host","role":"clanker-prod-1-node"}`),
		changeOf("aws_s3_bucket.this", `["delete"]`, owned("clanker-prod-1-backup-1")),
		changeOf("aws_s3_bucket_versioning.this", `["delete"]`,
			`{"id":"clanker-prod-1-backup-1","bucket":"clanker-prod-1-backup-1"}`),
		changeOf("aws_efs_file_system.this", `["delete"]`, owned("fs-1")),
		changeOf("aws_efs_mount_target.this", `["delete"]`,
			`{"id":"fsmt-1","file_system_id":"fs-1"}`),
		changeOf("aws_eks_cluster.this", `["delete"]`, owned("clanker-prod-1")),
		changeOf("aws_eks_access_policy_association.this", `["delete"]`,
			`{"id":"a","cluster_name":"clanker-prod-1"}`),
		changeOf("kubernetes_namespace_v1.app", `["delete"]`, `{"id":"app"}`),
		changeOf("helm_release.app", `["delete"]`, `{"id":"app"}`),
		changeOf("random_password.db", `["delete"]`, `{"id":"none"}`),
		changeOf("aws_vpc_security_group_ingress_rule.nodes", `["delete"]`, owned("sgr-1")),
		changeOf("aws_route53_record.apps", `["delete"]`,
			`{"id":"Z1_*.src-prod-1.example.com_A","name":"*.src-prod-1.example.com"}`),
		changeOf("aws_route53_record.escaped", `["delete"]`,
			`{"id":"Z1_x_A","name":"\\052.SRC-prod-1.example.com"}`),
		changeOf("aws_ssm_document.deploy", `["delete"]`, owned("clanker-prod-1-deploy-app")))
	summary, err := GuardLayerPlan(plan, "prod-1", "30-data", "removal")
	if err != nil {
		t.Fatal(err)
	}
	if want := (PlanSummary{Title: "removal", Destroy: 16}); summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}
	if got := summary.Describe("layer 30-data"); got != "The plan of layer 30-data (removal): "+
		"0 to add, 0 to change, 16 to destroy." {
		t.Errorf("the summary says %q", got)
	}
}

func TestTheLayerGuardRefusesWhatTheEnvironmentDidNotCreate(t *testing.T) {
	foreignRole := changeOf("aws_iam_role.borrowed", `["no-op"]`,
		`{"id":"team-role","tags_all":{"clanker_env":"prod-2"}}`)
	untaggedRole := changeOf("aws_iam_role.borrowed", `["no-op"]`, `{"id":"team-role"}`)
	attachment := changeOf("aws_iam_role_policy_attachment.borrowed", `["delete"]`,
		`{"id":"x","role":"team-role"}`)
	cases := []struct {
		name    string
		changes []string
		want    string
	}{
		{"a resource of another environment", []string{changeOf("aws_instance.host",
			`["delete"]`, `{"id":"i-1","tags_all":{"clanker_env":"prod-2"}}`)},
			"it would delete aws_instance.host (i-1), which carries clanker_env=prod-2"},
		{"a resource without the tag", []string{changeOf("aws_db_instance.this", `["delete"]`,
			`{"id":"db-1","tags_all":{"team":"x"}}`)},
			"it would delete aws_db_instance.this (db-1), which does not carry the tag"},
		{"a part of a resource that is not in the plan", []string{attachment},
			`it would delete aws_iam_role_policy_attachment.borrowed, which belongs to the ` +
				`aws_iam_role "team-role", and the plan holds no aws_iam_role with that ID`},
		{"a part of a resource of another environment", []string{foreignRole, attachment},
			"which belongs to the aws_iam_role team-role, which carries clanker_env=prod-2"},
		{"a part of a resource without the tag", []string{untaggedRole, attachment},
			"which belongs to the aws_iam_role team-role, which does not carry the tag"},
		{"a part without the attribute of its owner", []string{changeOf(
			"aws_route_table_association.a", `["delete"]`, `{"id":"rtbassoc-1"}`)},
			`which belongs to the aws_route_table "", and the plan holds no aws_route_table`},
		{"an import", []string{`{"address":"aws_vpc.this","mode":"managed","type":"aws_vpc",` +
			`"change":{"actions":["no-op"],"before":null,"importing":{"id":"vpc-team"}}}`},
			"it imports aws_vpc.this (vpc-team), a resource that this environment did not create"},
		{"a record of another environment", []string{changeOf("aws_route53_record.apps",
			`["delete"]`, `{"id":"Z1_x","name":"*.src-prod-10.example.com"}`)},
			"it would delete aws_route53_record.apps (*.src-prod-10.example.com), whose name " +
				"does not start with *.src-prod-1."},
		{"a record of another team", []string{changeOf("aws_route53_record.apps",
			`["update"]`, `{"id":"Z1_x","name":"www.example.com"}`)},
			"it would update aws_route53_record.apps (www.example.com), whose name"},
		{"a deploy document of another environment", []string{changeOf(
			"aws_ssm_document.deploy", `["delete"]`,
			`{"id":"team-deploy","tags_all":{"clanker_env":"prod-2"}}`)},
			"it would delete aws_ssm_document.deploy (team-deploy), which carries " +
				"clanker_env=prod-2"},
		{"a type that the guard does not know", []string{changeOf("aws_kinesis_stream.s",
			`["delete"]`, owned("stream"))},
			"a resource of the type aws_kinesis_stream, for which the guard does not know"},
	}
	for _, tc := range cases {
		plan := planOf(append([]string{changeOf("aws_vpc.new", `["create"]`, `null`)},
			tc.changes...)...)
		_, err := GuardLayerPlan(plan, "prod-1", "20-cluster", "removal")
		if err == nil || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), "the installer refused the plan of layer 20-cluster "+
				"(removal), and nothing of it was applied") {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// The database of a layer is not the database of the control plane: the removal of the
// layer deletes it, and an apply of 00-bootstrap holds none.
func TestTheLayerGuardLeavesTheDatabaseRuleToTheHomeStack(t *testing.T) {
	plan := planOf(changeOf("aws_db_instance.this", `["delete","create"]`, owned("db-1")))
	if _, err := GuardLayerPlan(plan, "prod-1", "30-data", "apply"); err != nil {
		t.Errorf("a replacement of the database of 30-data: %v", err)
	}
	if _, err := guardPlan(plan, "prod-1", "phase 1"); err == nil {
		t.Error("the home stack let phase 1 replace the database of the control plane")
	}
}

// layerSources are the directories of the Terraform code that the layers on AWS run: the
// stacks and the modules that they use.
var layerSources = []string{"stacks/aws", "modules/aws", "modules/shared"}

// declaredTypes returns the resource types that the .tf files below the directories of
// platform declare.
func declaredTypes(t *testing.T, platform fs.FS, dirs []string) map[string]bool {
	t.Helper()
	declared := regexp.MustCompile(`(?m)^resource "([a-z0-9_]+)"`)
	found := map[string]bool{}
	for _, dir := range dirs {
		err := fs.WalkDir(platform, dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(name, ".tf") {
				return err
			}
			text, err := fs.ReadFile(platform, name)
			for _, match := range declared.FindAllStringSubmatch(string(text), -1) {
				found[match[1]] = true
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

// layerLists returns in how many lists of the guard of the layers a type is.
func layerLists(kind string) int {
	lists := 0
	if slices.Contains(layerTaggedTypes, kind) {
		lists++
	}
	if _, isPart := layerParts[kind]; isPart {
		lists++
	}
	if _, isNamed := layerNamedTypes[kind]; isNamed {
		lists++
	}
	if layerRules.outside(kind) {
		lists++
	}
	return lists
}

// Each resource type of the layers on AWS must be in one list of the guard, or the removal
// stops at the first layer that has one.
func TestEveryTypeOfTheLayersIsKnownToTheGuard(t *testing.T) {
	found := declaredTypes(t, os.DirFS("../../platform"), layerSources)
	if len(found) < 40 || !found["aws_eks_cluster"] || !found["helm_release"] {
		t.Fatalf("found %d types: %v", len(found), found)
	}
	for kind := range found {
		if lists := layerLists(kind); lists != 1 {
			t.Errorf("the type %s is in %d lists of the guard of the layers, want 1", kind, lists)
		}
	}
	for _, part := range layerParts {
		if !slices.Contains(layerTaggedTypes, part.owner) {
			t.Errorf("a part belongs to %s, which the guard does not know as tagged", part.owner)
		}
	}
}
