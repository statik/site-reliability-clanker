package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/forge"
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

// plannedUpdate opens the pull request of a release and plans its work item, an update of
// the platform code of layer 20-cluster of the local environment. The layer is planned at
// apply time, so the plan needs no runner.
func plannedUpdate(t *testing.T, orch *orchestrator.Orchestrator, release string) string {
	t.Helper()
	branch := forge.ReleaseBranchPrefix + release
	if _, err := orch.Forge.Commit(forge.CommitRequest{Repo: orchestrator.PlatformRepo,
		Branch: branch, Base: "main", Author: forge.ReleaseAuthor, Message: "Release " + release,
		Files: map[string]string{"platform/RELEASE": release + "\n"}}); err != nil {
		t.Fatal(err)
	}
	pr, err := orch.Forge.OpenPull(forge.PullRequest{Repo: orchestrator.PlatformRepo,
		Branch: branch, Title: "Update the platform code to release " + release,
		Author: forge.ReleaseAuthor}, "now")
	if err != nil {
		t.Fatal(err)
	}
	wi, err := orch.Create(orchestrator.NewWorkItem{Title: pr.Title,
		Kind: orchestrator.KindPlatformUpdate, Env: "local", Layers: []string{"20-cluster"},
		Trigger: "test", Actor: forge.ReleaseAuthor})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orch.DB.Exec(`UPDATE work_items SET pr_id = $1 WHERE id = $2`, pr.ID,
		wi.ID); err != nil {
		t.Fatal(err)
	}
	if wi, err = orch.PlanWorkItem(context.Background(), wi.ID); err != nil ||
		wi.State != orchestrator.StateAwaitingApproval {
		t.Fatalf("release %s: state %s, %v; want AwaitingApproval", release, wi.State, err)
	}
	return wi.ID
}

// catchUpOf returns the catch-up of carol, who last saw the dashboard before every work item.
func catchUpOf(t *testing.T, orch *orchestrator.Orchestrator) map[string]any {
	t.Helper()
	items, err := orch.List()
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Orch: orch, Audit: orch.Audit}
	catchUp, err := s.catchUp(orchestrator.User{Name: "carol",
		LastSeen: "2026-01-01T00:00:00.000Z"}, items)
	if err != nil {
		t.Fatal(err)
	}
	return catchUp
}

// An update of the platform code that a newer one superseded waits for no decision: the
// catch-up does not count it, and a decision on it answers 409 with the newer one.
func TestASupersededUpdateWaitsForNoDecision(t *testing.T) {
	handler, orch := withRunAgain(t)
	older := plannedUpdate(t, orch, "v2")
	newer := plannedUpdate(t, orch, "v3")
	if catchUp := catchUpOf(t, orch); catchUp["waiting"] != 1 || catchUp["failed"] != 0 {
		t.Errorf("catch-up = %+v; want one decision that waits, for %s", catchUp, newer)
	}
	detail := detailOf(t, handler, older)
	if detail.WorkItem.State != orchestrator.StateSuperseded ||
		detail.Links.SupersededBy != newer || detail.RunAgain.Possible {
		t.Errorf("detail of %s = %+v, want Superseded by %s with no action", older, detail,
			newer)
	}
	answer := send(handler, http.MethodPost, "/api/v1/work-items/"+older+"/decision", "alice",
		`{"decision":"approve"}`)
	if answer.Code != http.StatusConflict ||
		!strings.Contains(answer.Body.String(), newer+" superseded it") {
		t.Errorf("a decision on %s: %d %s, want 409 that names %s", older, answer.Code,
			answer.Body, newer)
	}
}
