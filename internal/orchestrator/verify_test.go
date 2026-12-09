package orchestrator

import (
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// roleChange is the plan JSON of a change of a Kubernetes role: the tier policy makes it T3.
const roleChange = `{"resource_changes": [{"address": "kubernetes_role_v1.reader",
	"mode": "managed", "type": "kubernetes_role_v1", "name": "reader",
	"change": {"actions": ["update"], "before": {}, "after": {}}}]}`

// The approval of a change covers its rollback only up to the tier of that approval. A
// rollback with a plan of a higher tier is refused before it applies or merges anything.
func TestARollbackAboveTheTierOfTheOriginalApprovalIsRefused(t *testing.T) {
	o := recordsOrchestrator(t, "3.4.0", nil)
	wi := appliedChange(t, o, map[string]string{harborTfvars: harborVars("3.5.0", 2)})
	runners, _ := o.Runners.(*fakeRunners)
	runners.result.PlanJSON = []byte(roleChange)
	wi = verifyFails(t, o, wi)
	if wi.State != StateFailed {
		t.Fatalf("state %s; want Failed", wi.State)
	}
	failed := eventsOf(t, o, wi.ID)["rollback.failed"]
	if len(failed) != 1 || !strings.Contains(failed[0].Summary, "is tier T3, above tier T2 of "+
		"the original approval: a human must approve it") {
		t.Fatalf("rollback.failed events %+v; want one for the tier", failed)
	}
	for _, job := range runners.jobs {
		if job.Kind != jobspec.KindPlan {
			t.Errorf("the rollback ran a %s job; want only plans", job.Kind)
		}
	}
	restored, err := o.Forge.ReadFile(PlatformRepo, "main", harborTfvars)
	if err != nil || restored != harborVars("3.5.0", 2) {
		t.Errorf("main has %q, %v; want the change, with the rollback not merged", restored, err)
	}
}
