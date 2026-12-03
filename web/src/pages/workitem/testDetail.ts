import type { Approval, Job, Plan, WorkItem, WorkItemDetail } from "@/api/types";

const CREATED = "2026-11-21T02:00:00.000Z";

/** A work item detail for the tests of the work item page: a blank slate in state Detected. */
export function testDetail(item: Partial<WorkItem> = {},
  detail: Partial<Omit<WorkItemDetail, "work_item">> = {}): WorkItemDetail {
  const workItem: WorkItem = {
    id: "WI-0001", title: "Blank-slate deployment of local", kind: "blank-slate", env: "local",
    layers: ["10-network", "20-cluster"], state: "Detected", tier: "", tier_rule: "",
    trigger: "First run", pr_id: 0, commit: "", base_commit: "", summary: "",
    explanation: { sentence: "", why: "", downtime: "", user_effect: "", cost_change: "",
      duration: "", pre_checks: [], backup: "", rollback: "", verification: "",
      if_deferred: "", source: "template" },
    scheduled_for: "", maintenance_window: "", rollback_of: "", retry_of: "",
    created_at: CREATED, updated_at: CREATED, ...item,
  };
  return {
    work_item: workItem, plans: [], approvals: [], jobs: [], events: [], approvers_required: 1,
    valid_approvers: [], deferred_layers: [], layer_previews: [], grants: [],
    outcome: { state: workItem.state, from: "", by: "", reason: "", at: CREATED },
    links: { retried_by: "", rolled_back_by: "", superseded_by: "" },
    run_again: { possible: false, reason: "WI-0001 is in state Detected", roles: ["admin"] },
    verify_again: { possible: false, reason: "WI-0001 is in state Detected",
      roles: ["approver", "admin"] },
    ...detail,
  };
}

export function testJob(change: Partial<Job> = {}): Job {
  return { id: 7, work_item: "WI-0001", layer: "10-network", kind: "plan", status: "running",
    grant_id: "", tool_digest: "", started_at: CREATED, ended_at: "", ...change };
}

export function testPlan(layer: string): Plan {
  return { id: 3, work_item: "WI-0001", layer, commit: "c0ffee", plan_sha256: "abc",
    facts: { add: 1, change: 0, destroy: 0, replace: 0, resources: [], outputs: [] },
    policy: { tier: "T3", rule: "network", reasons: [], create_only: true },
    superseded: false, created_at: CREATED };
}

export function testApproval(approver: string, decision = "approve"): Approval {
  return { id: 1, work_item: "WI-0001", approver, decision, comment: "", commit: "c0ffee",
    plan_hashes: {}, at: CREATED };
}
