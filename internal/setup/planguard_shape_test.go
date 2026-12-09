package setup

import (
	"strings"
	"testing"
)

// instanceWithNetworkTags is the state of a Compute Engine instance as `tofu show -json`
// gives it: tags is a list of network tags, and the labels are a map.
func instanceWithNetworkTags(env string) string {
	return `{"id":"projects/p/zones/z/instances/keycloak","name":"keycloak",` +
		`"tags":["a"],"labels":{"clanker_env":"` + env + `"},` +
		`"effective_labels":{"clanker_env":"` + env + `"}}`
}

func TestTheGCPGuardReadsAnInstanceWithNetworkTags(t *testing.T) {
	plan := func(env string) []byte {
		return planOf(
			changeOf("google_compute_instance.keycloak", `["update"]`,
				instanceWithNetworkTags(env)),
			changeOf("google_project_iam_member.keycloak_writes_logs", `["create"]`, `null`))
	}
	want := PlanSummary{Title: "apply", Add: 1, Change: 1}
	summary, err := guardGCPPlan(plan("prod-1"), "prod-1", "apply")
	if err != nil {
		t.Fatal(err)
	}
	if summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}
	summary, err = guardGCPPlan(plan("prod-2"), "prod-1", "apply")
	if err == nil || !strings.Contains(err.Error(), "carries clanker_env=prod-2") {
		t.Errorf("error = %v, want a refusal of the label of another environment", err)
	}
	if summary != want {
		t.Errorf("summary of a refused plan = %+v, want %+v", summary, want)
	}
}

func TestTheGuardStillReadsTagsThatAreAMap(t *testing.T) {
	plan := planOf(changeOf("aws_ssm_parameter.core", `["update"]`,
		`{"id":"/src/prod-1/X","tags":{"clanker_env":"prod-1"}}`))
	if _, err := guardPlan(plan, "prod-1", "phase 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := guardPlan(plan, "prod-2", "phase 2"); err == nil {
		t.Error("the guard passed a parameter of another environment")
	}
}
