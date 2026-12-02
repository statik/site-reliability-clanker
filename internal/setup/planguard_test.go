package setup

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

// planOf builds the JSON of `tofu show -json` of a plan from its resource changes.
func planOf(changes ...string) []byte {
	return []byte(`{"format_version":"1.2","resource_changes":[` +
		strings.Join(changes, ",") + `]}`)
}

func changeOf(address, actions, before string) string {
	kind, _, _ := strings.Cut(address, ".")
	return `{"address":"` + address + `","mode":"managed","type":"` + kind +
		`","change":{"actions":` + actions + `,"before":` + before + `}}`
}

const ownTags = `{"id":"sg-1","tags_all":{"clanker_env":"prod-1","example:owner":"x"}}`

func TestTheGuardCountsAPlanAsOpenTofuDoes(t *testing.T) {
	plan := planOf(
		changeOf("aws_lb.this", `["create"]`, `null`),
		changeOf("aws_security_group.core", `["update"]`, ownTags),
		changeOf("aws_security_group.runner", `["delete","create"]`, ownTags),
		changeOf("aws_security_group.database", `["create","delete"]`, ownTags),
		changeOf("aws_ssm_parameter.core", `["delete"]`, `{"id":"/src/prod-1/X",`+
			`"tags":{"clanker_env":"prod-1"}}`),
		changeOf("aws_autoscaling_group.core", `["delete"]`, `{"id":"clanker-prod-1-core",`+
			`"tag":[{"key":"Name","value":"core"},{"key":"clanker_env","value":"prod-1"}]}`),
		changeOf("aws_route53_record.alias", `["update"]`, `{"id":"Z1_src-prod-1"}`),
		changeOf("aws_lb_listener.https", `["no-op"]`, ownTags),
		`{"address":"data.aws_vpc.this","mode":"data","type":"aws_vpc",`+
			`"change":{"actions":["read"],"before":null}}`)
	summary, err := guardPlan(plan, "prod-1", "phase 2")
	if err != nil {
		t.Fatal(err)
	}
	want := PlanSummary{Title: "phase 2", Add: 3, Change: 2, Destroy: 4}
	if summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}
	if summary.String() != "The plan of the home stack (phase 2): 3 to add, 2 to change, "+
		"4 to destroy." {
		t.Errorf("text = %q", summary.String())
	}
}

func TestTheGuardRefusesWhatThisEnvironmentDidNotCreate(t *testing.T) {
	cases := []struct {
		name, change, want string
	}{
		{"an import", `{"address":"aws_security_group.core","mode":"managed",` +
			`"type":"aws_security_group","change":{"actions":["no-op"],"before":null,` +
			`"importing":{"id":"sg-foreign"}}}`,
			"it imports aws_security_group.core (sg-foreign), a resource that this " +
				"environment did not create"},
		{"an update without the tag", changeOf("aws_security_group.core", `["update"]`,
			`{"id":"sg-foreign","tags_all":{"team":"other"}}`),
			"it would update aws_security_group.core (sg-foreign), which does not carry " +
				"the tag clanker_env"},
		{"a delete of another environment", changeOf("aws_lb.this", `["delete"]`,
			`{"id":"arn:lb","tags_all":{"clanker_env":"prod-2"}}`),
			"it would delete aws_lb.this (arn:lb), which carries clanker_env=prod-2"},
		{"a replace without tags", changeOf("aws_db_instance.core", `["delete","create"]`,
			`{"id":"db-1","tags_all":null}`),
			"it would replace aws_db_instance.core (db-1), which does not carry the tag"},
		{"a group without the tag block", changeOf("aws_autoscaling_group.core",
			`["delete"]`, `{"id":"asg","tag":[{"key":"Name","value":"x"}]}`),
			"it would delete aws_autoscaling_group.core (asg), which does not carry the tag"},
		{"an unknown type", changeOf("aws_instance.other", `["delete"]`,
			`{"id":"i-1","tags_all":{"clanker_env":"prod-1"}}`),
			"a resource of the type aws_instance, for which the guard does not know"},
		{"an unknown action", changeOf("aws_lb.this", `["forget"]`, ownTags),
			"it would forget aws_lb.this, an action that the guard does not know"},
	}
	for _, tc := range cases {
		plan := planOf(changeOf("aws_lb.new", `["create"]`, `null`), tc.change)
		summary, err := guardPlan(plan, "prod-1", "removal")
		if err == nil || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), "the installer refused the plan of the home stack "+
				"(removal), and nothing of it was applied") {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
		if summary.Title != "removal" || summary.Add < 1 {
			t.Errorf("%s: the summary of a refused plan = %+v, want its counts", tc.name,
				summary)
		}
	}
	if _, err := guardPlan([]byte("not json"), "prod-1", "phase 1"); err == nil {
		t.Error("a plan that is not JSON passed")
	}
}

func TestOnlyTheRemovalMayReplaceOrDeleteTheDatabase(t *testing.T) {
	ownDatabase := `{"id":"db-1","tags_all":{"clanker_env":"prod-1"}}`
	for _, actions := range []string{`["delete","create"]`, `["create","delete"]`,
		`["delete"]`} {
		plan := planOf(changeOf("aws_db_instance.core", actions, ownDatabase))
		_, err := guardPlan(plan, "prod-1", "phase 1")
		if err == nil || !strings.Contains(err.Error(), "the database aws_db_instance.core, "+
			"which holds all state of the control plane") {
			t.Errorf("phase 1 with %s: err = %v, want a refusal", actions, err)
		}
		if _, err := guardPlan(plan, "prod-1", removalTitle); err != nil {
			t.Errorf("the removal with %s: %v", actions, err)
		}
	}
	plan := planOf(changeOf("aws_db_instance.core", `["update"]`, ownDatabase),
		changeOf("aws_db_parameter_group.core", `["create"]`, `null`),
		changeOf("aws_cloudwatch_metric_alarm.database", `["update"]`,
			`{"id":"a","tags_all":{"clanker_env":"prod-1"}}`))
	if _, err := guardPlan(plan, "prod-1", "phase 1"); err != nil {
		t.Errorf("an update of the database in phase 1: %v", err)
	}
}

// Each resource type of the home stack must be in one list of the guard, or the guard
// refuses every change of it.
func TestEveryTypeOfTheHomeStackIsKnownToTheGuard(t *testing.T) {
	files, err := stack.AWS()
	if err != nil {
		t.Fatal(err)
	}
	declared := regexp.MustCompile(`(?m)^resource "([a-z0-9_]+)"`)
	found := map[string]bool{}
	err = fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(name, ".tf") {
			return err
		}
		text, err := fs.ReadFile(files, name)
		for _, match := range declared.FindAllStringSubmatch(string(text), -1) {
			found[match[1]] = true
		}
		return err
	})
	if err != nil || len(found) < 20 {
		t.Fatalf("found %d types, %v", len(found), err)
	}
	for kind := range found {
		lists := 0
		for _, list := range [][]string{taggedTypes, tagBlockTypes, untaggedTypes} {
			if slices.Contains(list, kind) {
				lists++
			}
		}
		if lists != 1 {
			t.Errorf("the type %s is in %d lists of the guard, want 1", kind, lists)
		}
	}
}
