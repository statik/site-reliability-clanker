package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// mergedAddition adds nginx to the environment local of packsOrchestrator, merges the
// addition and records nginx, as the apply of the addition does.
func mergedAddition(t *testing.T, o *Orchestrator) WorkItem {
	t.Helper()
	ctx := context.Background()
	add, err := o.AddPack(ctx, "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if add, err = o.Get(add.ID); err != nil {
		t.Fatal(err)
	}
	if err := o.mergePull(add, "merged"); err != nil {
		t.Fatal(err)
	}
	if err := o.packsMerged(ctx, add); err != nil {
		t.Fatal(err)
	}
	if err := o.setState(&add, StateDone, "test", "test"); err != nil {
		t.Fatal(err)
	}
	return add
}

// runbookRefs returns the runbooks of the head of main as <pack>/<name>.
func runbookRefs(t *testing.T, o *Orchestrator) []string {
	t.Helper()
	definitions, err := o.Runbooks()
	if err != nil {
		t.Fatal(err)
	}
	refs := []string{}
	for _, definition := range definitions {
		refs = append(refs, definition.Pack+"/"+definition.Name)
	}
	return refs
}

// The pull request of an addition shows the runbooks of the pack, and its merge commits
// them to jobs/<pack>/ as the approval saw them. A runbook of the added pack runs in the
// namespace of that pack, once a person signs its standing approval.
func TestTheRunbooksOfAnAddedPackComeWithItsApproval(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	add := mergedAddition(t, o)
	files, _ := pullFiles(t, o, add)
	script := files["apps/nginx/runbooks/restart-component.sh"]
	if script == "" || files["apps/nginx/runbooks/restart-component.json"] == "" {
		t.Fatalf("the pull request of the addition has no runbooks of nginx")
	}
	if got, err := o.Forge.ReadFile(RunbooksRepo, "main",
		"jobs/nginx/restart-component.sh"); err != nil || got != script {
		t.Errorf("the runbooks repository has %q, %v; want the script of the pull request", got,
			err)
	}
	refs := runbookRefs(t, o)
	if !slices.Contains(refs, "nginx/restart-component") ||
		!slices.Contains(refs, "paperboat/restart-component") {
		t.Errorf("runbooks %v, want those of both packs", refs)
	}
	ctx := context.Background()
	req := RunbookRequest{Env: "local", Pack: "nginx", Name: "restart-component",
		Params: map[string]string{"component": "server"}, Actor: "alice"}
	if _, err := o.RunRunbook(ctx, req); err == nil ||
		!strings.Contains(err.Error(), "no standing approval") {
		t.Fatalf("a run before a signature: %v", err)
	}
	if err := o.SignStandingApproval("nginx", "restart-component", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(o.DB, "local", pack.TargetsLayer, map[string]any{
		"app_domain": "127-0-0-1.sslip.io", pack.TargetsOutput: map[string]any{
			"paperboat": map[string]any{"application": "paperboat", "data": "clanker-data"},
			"nginx":     map[string]any{"application": "nginx", "data": "clanker-data"},
		}}, "then"); err != nil {
		t.Fatal(err)
	}
	run, err := o.RequestRunbook(req)
	if err != nil {
		t.Fatal(err)
	}
	job, err := o.runbookJob(req, run.Commit)
	if err != nil {
		t.Fatal(err)
	}
	if run.State != StateApproved || run.Kind != "runbook:nginx/restart-component" ||
		!slices.Equal(run.Packs, []string{"nginx"}) ||
		job.Spec.Runbook != "nginx/restart-component" || job.Spec.Namespace != "nginx" {
		t.Errorf("run %+v, job %+v; want nginx/restart-component in the namespace nginx", run,
			job.Spec)
	}
}

// The merge of a removal takes the runbooks of the pack and their standing approvals away;
// the runbooks of the other pack stay.
func TestTheRunbooksOfARemovedPackGoWithTheirStandingApprovals(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	mergedAddition(t, o)
	if err := o.SignStandingApproval("nginx", "restart-component", "alice"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	remove, err := o.RemovePack(ctx, "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if err := o.mergePull(remove, "merged"); err != nil {
		t.Fatal(err)
	}
	if err := o.packsMerged(ctx, remove); err != nil {
		t.Fatal(err)
	}
	refs := runbookRefs(t, o)
	ofNginx := func(ref string) bool { return strings.HasPrefix(ref, "nginx/") }
	if slices.ContainsFunc(refs, ofNginx) ||
		!slices.Contains(refs, "paperboat/restart-component") {
		t.Errorf("runbooks after the removal %v, want those of paperboat only", refs)
	}
	if signer, err := o.StandingApprover("nginx", "restart-component"); err != nil || signer != "" {
		t.Errorf("the standing approval of a removed runbook: %q, %v", signer, err)
	}
	events, err := o.Audit.Query(audit.Filter{Types: []string{"runbooks.removed"}})
	if err != nil || len(events) != 1 {
		t.Fatalf("events %+v, %v", events, err)
	}
	if revoked, _ := events[0].Data["standing_approvals_revoked"].([]any); len(revoked) != 1 ||
		revoked[0] != "restart-component" {
		t.Errorf("the event names the revoked approvals %v", events[0].Data)
	}
}

// flattenRunbooks puts the runbooks of the first pack back where a runbooks repository from
// before several packs had them, jobs/<name>, and returns that commit.
func flattenRunbooks(t *testing.T, o *Orchestrator) string {
	t.Helper()
	head, err := o.Forge.Head(RunbooksRepo, "main")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := o.Forge.Tree(RunbooksRepo, head, "jobs/paperboat")
	if err != nil || len(tree) == 0 {
		t.Fatalf("the runbooks of paperboat: %v, %v", tree, err)
	}
	files, deletes := map[string]string{}, []string{}
	for _, entry := range tree {
		old := "jobs/paperboat/" + entry.Name
		files["jobs/"+entry.Name], err = o.Forge.ReadFile(RunbooksRepo, head, old)
		if err != nil {
			t.Fatal(err)
		}
		deletes = append(deletes, old)
	}
	commit, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: "test", Message: "The layout before several packs", Files: files,
		Deletes: deletes})
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

// oldRun records a run of a runbook as a core from before several packs did: of kind
// runbook:<name>, at a commit of the old layout, with the request of its inputs.
func oldRun(t *testing.T, o *Orchestrator, name, commit, state string) WorkItem {
	t.Helper()
	wi, err := o.Create(NewWorkItem{Title: "Runbook: " + name, Kind: "runbook:" + name,
		Env: "local", Actor: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	o.emit(audit.Event{Type: "runbook.requested", Actor: "carol", Env: "local",
		WorkItem: wi.ID, Data: map[string]any{"runbook": name, "commit": commit}})
	wi.Commit, wi.Tier = commit, "T1"
	if err := o.save(wi); err != nil {
		t.Fatal(err)
	}
	if err := o.setState(&wi, state, "test", "test"); err != nil {
		t.Fatal(err)
	}
	return wi
}

// The first start of the new core moves the runbooks of a repository from before several
// packs to jobs/<first pack>/, with their standing approvals and the kinds of their runs, in
// one commit, and a second start changes nothing. The routine runbook of the first pack runs
// with its old signature; a failed run runs again from the head; a run that waited for a
// decision at the old commit fails when it starts, with the reason.
func TestTheRunbooksOfTheFirstPackMoveToItsDirectory(t *testing.T) {
	o, runners := runbookOrchestrator(t, nil)
	flat := flattenRunbooks(t, o)
	if err := store.SetKV(o.DB, "standing_approval.restart-component", "carol"); err != nil {
		t.Fatal(err)
	}
	failed := oldRun(t, o, "db-backup", flat, StateFailed)
	waiting := oldRun(t, o, "db-backup", flat, StateApproved)
	if err := o.MigrateRunbooks("paperboat"); err != nil {
		t.Fatal(err)
	}
	head, err := o.Forge.Head(RunbooksRepo, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.MigrateRunbooks("paperboat"); err != nil {
		t.Fatal(err)
	}
	if again, _ := o.Forge.Head(RunbooksRepo, "main"); again != head {
		t.Errorf("a second migration made the commit %s", again)
	}
	if refs := runbookRefs(t, o); !slices.Contains(refs, "paperboat/restart-component") {
		t.Fatalf("runbooks after the move %v", refs)
	}
	ctx := context.Background()
	run, err := o.RunRunbook(ctx, RunbookRequest{Env: "local", Pack: "paperboat",
		Name: "restart-component", Params: map[string]string{"component": "worker"},
		Actor: "carol"})
	if err != nil || run.State != StateDone || len(runners.jobs) != 1 {
		t.Fatalf("the routine runbook with its old signature: %+v, %v", run, err)
	}
	if failed, err = o.Get(failed.ID); err != nil || failed.Kind != "runbook:paperboat/db-backup" ||
		!slices.Equal(failed.Packs, []string{"paperboat"}) {
		t.Fatalf("the old failed run: %+v, %v", failed, err)
	}
	carol, err := o.GetUser("carol")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := o.RunAgain(failed.ID, carol); err != nil ||
		again.Kind != "runbook:paperboat/db-backup" {
		t.Errorf("the run again of the old run: %+v, %v", again, err)
	}
	if waiting, err = o.Get(waiting.ID); err != nil {
		t.Fatal(err)
	}
	ended, err := o.applyRunbook(ctx, waiting)
	if ended.State != StateFailed || err == nil ||
		!strings.Contains(err.Error(), "no definition jobs/paperboat/db-backup.json") {
		t.Errorf("the run that waited at the old commit: %+v, %v; want Failed with the reason",
			ended, err)
	}
}
