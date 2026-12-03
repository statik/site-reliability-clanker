package api

import (
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// verifiedUpdate stores an update of one layer of the local environment that applied it and
// ended Done after its verification.
func verifiedUpdate(t *testing.T, orch *orchestrator.Orchestrator, layer string) {
	t.Helper()
	wi, err := orch.Create(orchestrator.NewWorkItem{Title: "Update " + layer,
		Kind: "platform-update", Env: "local", Layers: []string{layer}, Trigger: "test",
		Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orch.DB.Exec(`INSERT INTO jobs (work_item, layer, kind, status, started_at)
		VALUES ($1, $2, 'apply', 'succeeded', 'then')`, wi.ID, layer); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{orchestrator.StateApplying, orchestrator.StateVerifying,
		orchestrator.StateDone} {
		if _, err := orch.Transition(wi.ID, state, "orchestrator", "test"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestASupersededFailureLinksTheLaterWorkAndIsNotCountedAsAFailure(t *testing.T) {
	handler, orch := withRunAgain(t)
	failed := verificationFailed(t, orch)
	s := &Server{Orch: orch, Audit: orch.Audit}
	since := orchestrator.User{Name: "carol", LastSeen: "2026-01-01T00:00:00.000Z"}
	failedCount := func() any {
		t.Helper()
		items, err := orch.List()
		if err != nil {
			t.Fatal(err)
		}
		catchUp, err := s.catchUp(since, items)
		if err != nil {
			t.Fatal(err)
		}
		return catchUp["failed"]
	}
	if count := failedCount(); count != 1 {
		t.Fatalf("failed before = %v, want 1", count)
	}
	verifiedUpdate(t, orch, "40-platform")
	if marked, err := orch.SupersedeFailures(); err != nil ||
		strings.Join(marked, ",") != failed.ID {
		t.Fatalf("marked %v, %v; want %s", marked, err, failed.ID)
	}
	detail := detailOf(t, handler, failed.ID)
	if detail.WorkItem.State != orchestrator.StateSuperseded ||
		detail.Links.SupersededBy != "WI-0002" || detail.RunAgain.Possible ||
		detail.VerifyAgain.Possible ||
		!strings.Contains(detail.Outcome.Reason, "its verification checked the whole") {
		t.Errorf("detail = %+v, want Superseded by WI-0002 with no action", detail)
	}
	if count := failedCount(); count != 0 {
		t.Errorf("failed after = %v, want 0: a superseded failure needs no attention", count)
	}
	if isOpen(orchestrator.StateSuperseded) {
		t.Error("a superseded work item counts as open")
	}
}
