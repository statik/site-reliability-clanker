import { describe, expect, it } from "vitest";
import { decisionGate, nextStep, outdatedApprovers, planProgress } from "@/pages/workitem/guide";
import { testApproval, testDetail, testJob, testPlan } from "@/pages/workitem/testDetail";

const FAILED = { state: "Failed", from: "Applying", by: "runner",
  reason: "the apply of 20-cluster failed", at: "2026-11-21T02:10:00.000Z" };

describe("decisionGate", () => {
  it("turns every button off while the plan runs and says how far it is", () => {
    for (const state of ["Detected", "Drafting", "Planned"]) {
      const gate = decisionGate(testDetail({ state }, { plans: [testPlan("10-network")],
        jobs: [testJob({ layer: "20-cluster" })] }), "admin");
      expect(gate.open).toEqual([]);
      expect(gate.note?.title).toBe("The plan is still running.");
      expect(gate.note?.subtitle).toContain("Plans saved for 10-network. Job 7 plans 20-cluster");
    }
  });

  it("turns every button on while the work item waits for approval", () => {
    const gate = decisionGate(testDetail({ state: "AwaitingApproval" }), "approver");
    expect(gate.open).toEqual(["approve", "schedule", "request_changes", "reject"]);
    expect(gate.note).toBeNull();
  });

  it("leaves a viewer no button", () => {
    const gate = decisionGate(testDetail({ state: "AwaitingApproval" }), "viewer");
    expect(gate.open).toEqual([]);
    expect(gate.note?.title).toBe("You are signed in as a viewer.");
  });

  it("keeps Reject on while the work item waits for its window", () => {
    const gate = decisionGate(testDetail({ state: "Scheduled",
      scheduled_for: "2026-11-22T02:00:00.000Z" }), "approver");
    expect(gate.open).toEqual(["reject"]);
    expect(gate.note?.title).toMatch(/^Scheduled for /);
  });

  it("does not say that a plan runs for a work item that has no plan", () => {
    const gate = decisionGate(testDetail({ state: "Detected", kind: "debug-session",
      layers: [] }), "admin");
    expect(gate.open).toEqual([]);
    expect(gate.note?.title).toBe("This work item does not wait for approval: Detected.");
  });

  it("says that a work item that went on no longer waits", () => {
    for (const [state, label] of [["Failed", "Failed"], ["Applying", "Applying"],
      ["Done", "Done"], ["ChangesRequested", "Changes requested"]] as const) {
      const gate = decisionGate(testDetail({ state }), "admin");
      expect(gate.open).toEqual([]);
      expect(gate.note?.title).toBe(`This work item no longer waits for approval: ${label}.`);
    }
  });
});

describe("planProgress", () => {
  it("says that no job runs when the plan waits for other work", () => {
    expect(planProgress(testDetail())).toBe("No plan is saved yet. No plan job runs right " +
      "now: a plan waits while other work on local plans or applies.");
  });

  it("says that the explanation is written after the plans", () => {
    expect(planProgress(testDetail({ state: "Planned" }, { plans: [testPlan("10-network")] })))
      .toContain("explanation and the review");
  });

  it("does not count a superseded plan", () => {
    const old = { ...testPlan("30-data"), superseded: true };
    expect(planProgress(testDetail({}, { plans: [old] }))).toMatch(/^No plan is saved yet/);
  });
});

describe("outdatedApprovers", () => {
  it("lists each person whose approval no longer counts, once", () => {
    const approvals = [testApproval("alice"), testApproval("alice"), testApproval("bob"),
      testApproval("carol", "reject")];
    expect(outdatedApprovers(["bob"], approvals)).toEqual(["alice"]);
    expect(outdatedApprovers(["alice", "bob"], approvals)).toEqual([]);
  });
});

describe("nextStep", () => {
  it("offers to run a failed work item again and says who failed it", () => {
    const step = nextStep(testDetail({ state: "Failed" }, { outcome: FAILED,
      run_again: { possible: true, roles: ["admin"] } }));
    expect(step.kind).toBe("error");
    expect(step.happened).toMatch(/^Failed by runner at .*, during Applying: the apply of /);
    expect(step.action).toBe("run-again");
    expect(step.next).toContain("new plan and a new approval");
  });

  it("links a failed work item to the work item that runs it again", () => {
    const step = nextStep(testDetail({ state: "Failed" }, { outcome: FAILED,
      links: { retried_by: "WI-0002", rolled_back_by: "" },
      run_again: { possible: false, reason: "WI-0001 already runs again as WI-0002",
        blocker: "WI-0002", roles: ["admin"] } }));
    expect(step.action).toBeUndefined();
    expect(step.link).toEqual({ to: "/work/WI-0002", label: "Open WI-0002" });
    expect(step.next).toBe("It runs again as WI-0002.");
  });

  it("links the open work item that blocks a run again", () => {
    const reason = "WI-0004 is open (state Detected) and changes layer 20-cluster of local. " +
      "Wait until it ends";
    const step = nextStep(testDetail({ state: "Failed" }, { outcome: FAILED,
      run_again: { possible: false, reason, blocker: "WI-0004", roles: ["admin"] } }));
    expect(step.next).toBe(`${reason}.`);
    expect(step.link?.to).toBe("/work/WI-0004");
  });

  it("offers a debug session for a work item that failed in the verification", () => {
    const step = nextStep(testDetail({ state: "Failed" }, {
      outcome: { ...FAILED, from: "Verifying", by: "verifier" },
      run_again: { possible: false, reason: "every layer of WI-0001 was applied", roles: [] } }));
    expect(step.action).toBe("debug-session");
    expect(step.happened).toContain("Failed by verifier");
  });

  it("sends a failed runbook to the runbooks page", () => {
    const step = nextStep(testDetail({ state: "Failed", kind: "runbook:db-backup", layers: [] },
      { outcome: FAILED }));
    expect(step.link?.to).toBe("/runbooks");
    expect(step.action).toBeUndefined();
  });

  it("says that nothing in the core makes a requested change", () => {
    const step = nextStep(testDetail({ state: "ChangesRequested" }, {
      outcome: { ...FAILED, state: "ChangesRequested", from: "AwaitingApproval", by: "alice",
        reason: "pin the version" },
      run_again: { possible: true, roles: ["admin"] } }));
    expect(step.kind).toBe("warning");
    expect(step.next).toMatch(/^Nothing in the core makes the change/);
    expect(step.action).toBe("run-again");
  });

  it("links a rolled-back change to its rollback and offers a debug session", () => {
    const step = nextStep(testDetail({ state: "RolledBack", kind: "app-upgrade" }, {
      outcome: { ...FAILED, state: "RolledBack", from: "Verifying", by: "orchestrator" },
      links: { retried_by: "", rolled_back_by: "WI-0003" } }));
    expect(step.link?.to).toBe("/work/WI-0003");
    expect(step.action).toBe("debug-session");
  });

  it("sends a rejected blank slate to the overview", () => {
    const step = nextStep(testDetail({ state: "Rejected" }, {
      outcome: { ...FAILED, state: "Rejected", by: "alice", reason: "not this week" } }));
    expect(step.link?.to).toBe("/");
    expect(step.happened).toContain("Rejected by alice");
  });

  it("says when an earlier approval was for an older plan", () => {
    const step = nextStep(testDetail({ state: "AwaitingApproval" }, { approvers_required: 2,
      valid_approvers: ["bob"], approvals: [testApproval("alice"), testApproval("bob")] }));
    expect(step.happened).toBe("1 of 2 approvers. The approval of alice was for an older " +
      "plan and no longer counts.");
  });

  it("says what runs for a work item that has no plan", () => {
    expect(nextStep(testDetail({ state: "Drafting", kind: "incident", layers: [] })).title)
      .toBe("The investigator works on this incident.");
    expect(nextStep(testDetail({ state: "Detected", kind: "debug-session", layers: null })).title)
      .toBe("The debug session runs.");
  });

  it("says what runs while the change is applied", () => {
    const step = nextStep(testDetail({ state: "Applying" }, {
      jobs: [testJob({ kind: "apply", layer: "20-cluster" })] }));
    expect(step.happened).toBe("Job 7 runs apply of 20-cluster now.");
  });
});
