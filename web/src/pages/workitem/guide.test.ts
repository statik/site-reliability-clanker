import { describe, expect, it } from "vitest";
import type { Approval, Outcome, WorkItemDetail } from "@/api/types";
import { approvedBy, decisionGate, nextStep, outdatedApprovers, planProgress, shownApprovers }
  from "@/pages/workitem/guide";
import { testApproval, testDetail, testJob, testPlan } from "@/pages/workitem/testDetail";

/** The states of a work item in docs/API.md. */
const STATES = ["Detected", "Drafting", "Planned", "AwaitingApproval", "ChangesRequested",
  "Approved", "Scheduled", "Applying", "Verifying", "Done", "Failed", "RolledBack", "Rejected",
  "NeedsHuman", "Superseded"];

const FAILED = { state: "Failed", from: "Applying", by: "runner",
  reason: "the apply of 20-cluster failed", at: "2026-11-21T02:10:00.000Z" };

/** A run of restart-component that carol asked for and that waits for a decision. */
/** A change of tier T3 that carol proposed with a push. */
function pushedChange(mayApprove: boolean): WorkItemDetail {
  return testDetail({ state: "AwaitingApproval", kind: "change", layers: ["10-network"],
    tier: "T3" },
  { author: { name: "carol", may_approve: mayApprove },
    pull: { id: 4, repo: "platform-live", title: "Change the network", body: "",
      branch: "propose/network", base: "main", head_commit: "", base_commit: "",
      state: "open", author: "carol", work_item: "WI-0001", created_at: "", merged_at: "" } });
}

function run(mayApprove: boolean): WorkItemDetail {
  return testDetail({ state: "AwaitingApproval", kind: "runbook:restart-component", layers: [] },
    { requester: { name: "carol", may_approve: mayApprove } });
}

describe("decisionGate", () => {
  it("turns every button off while the plan runs and says how far it is", () => {
    for (const state of ["Detected", "Drafting", "Planned"]) {
      const gate = decisionGate(testDetail({ state }, { plans: [testPlan("10-network")],
        jobs: [testJob({ layer: "20-cluster" })] }), "admin");
      expect(gate.open).toEqual([]);
      expect(gate.form).toBe("disabled");
      expect(gate.note?.title).toBe("The plan is still running.");
      expect(gate.note?.subtitle).toContain("Plans saved for 10-network. Job 7 plans 20-cluster");
    }
  });

  it("turns every button on while the work item waits for approval", () => {
    const gate = decisionGate(testDetail({ state: "AwaitingApproval" }), "approver");
    expect(gate.open).toEqual(["approve", "schedule", "request_changes", "reject"]);
    expect(gate.form).toBe("open");
    expect(gate.note).toBeNull();
  });

  it("leaves a viewer no button, but shows the form while a decision is to come", () => {
    const gate = decisionGate(testDetail({ state: "AwaitingApproval" }), "viewer");
    expect(gate.open).toEqual([]);
    expect(gate.form).toBe("disabled");
    expect(gate.note?.title).toBe("You are signed in as a viewer.");
  });

  it("keeps Reject on while the work item waits for its window and names the approver", () => {
    const gate = decisionGate(testDetail({ state: "Scheduled",
      scheduled_for: "2026-11-22T02:00:00.000Z" }, { approvals: [testApproval("alice")] }),
    "approver");
    expect(gate.open).toEqual(["reject"]);
    expect(gate.form).toBe("open");
    expect(gate.note?.title).toMatch(/^Scheduled for /);
    expect(gate.note?.subtitle).toMatch(/^Approved by alice\. To cancel the apply/);
  });

  it("says that a scheduled work item is approved when the approvals are not known", () => {
    const gate = decisionGate(testDetail({ state: "Scheduled",
      scheduled_for: "2026-11-22T02:00:00.000Z" }), "approver");
    expect(gate.note?.subtitle).toMatch(/^The change is approved\. To cancel the apply/);
  });

  it.each([
    ["Detected", "disabled"], ["Drafting", "disabled"], ["Planned", "disabled"],
    ["AwaitingApproval", "open"], ["Scheduled", "open"], ["ChangesRequested", "hidden"],
    ["Approved", "hidden"], ["Applying", "hidden"], ["Verifying", "hidden"], ["Done", "hidden"],
    ["Failed", "hidden"], ["RolledBack", "hidden"], ["Rejected", "hidden"],
  ])("shows the form of a work item in %s as %s", (state, form) => {
    expect(decisionGate(testDetail({ state }), "approver").form).toBe(form);
  });

  it("points an incident that needs a human to the actions at the top of the page", () => {
    const gate = decisionGate(testDetail({ state: "NeedsHuman", kind: "incident", layers: [] }),
      "admin");
    expect(gate.form).toBe("hidden");
    expect(gate.note).toEqual({ title: "This incident does not need approval.",
      subtitle: "A person decides its next step with the actions at the top of the page." });
  });

  it("offers Approve and Reject for a run of a runbook, and no request for changes", () => {
    const gate = decisionGate(testDetail({ state: "AwaitingApproval",
      kind: "runbook:restart-component", layers: [] }), "approver");
    expect(gate.open).toEqual(["approve", "schedule", "reject"]);
    expect(gate.form).toBe("open");
    expect(gate.note?.title).toBe("This run waits for a decision.");
    expect(gate.note?.subtitle).toContain("A run has no change to request.");
  });

  it("lets the person who asked for a run only reject it, and says who decides", () => {
    const own = decisionGate(run(false), "admin", "carol");
    expect(own.open).toEqual(["reject"]);
    expect(own.note).toEqual({ title: "You asked for this run.",
      subtitle: "The approval settings need another person to approve it. Ask another " +
        "approver or an admin to decide on this page. You can still reject it." });
    const other = decisionGate(run(false), "approver", "alice");
    expect(other.open).toEqual(["approve", "schedule", "reject"]);
    expect(other.note?.subtitle).toMatch(/^carol asked for it, so another approver decides\. /);
    const alone = decisionGate(run(true), "admin", "carol");
    expect(alone.open).toEqual(["approve", "schedule", "reject"]);
    expect(alone.note?.subtitle).toMatch(/^carol asked for it\. The approval settings let one /);
  });

  it("lets the author of a pushed change of tier T3 only reject it, and names the author", () => {
    const own = decisionGate(pushedChange(false), "admin", "carol");
    expect(own.open).toEqual(["reject"]);
    expect(own.note?.title).toBe("You proposed this change.");
    expect(own.note?.subtitle).toContain("You can still reject it.");
    const other = decisionGate(pushedChange(false), "approver", "alice");
    expect(other.open).toEqual(["approve", "schedule", "request_changes", "reject"]);
    expect(other.note?.title).toBe("carol proposed this change with a push to propose/network.");
    expect(other.note?.subtitle).toBe("A change of tier T3 needs other people than carol to " +
      "approve it. carol can still reject it.");
    const alone = decisionGate(pushedChange(true), "admin", "carol");
    expect(alone.open).toEqual(["approve", "schedule", "request_changes", "reject"]);
    expect(alone.note?.subtitle).toBe("carol may approve it too.");
  });

  it("says whether a standing approval or a decision covered a run of a runbook", () => {
    const runbook = { kind: "runbook:db-backup", layers: [], tier_rule: "standing-approval",
      summary: "Runs the db-backup runbook under the standing approval that alice signed." };
    expect(decisionGate(testDetail({ ...runbook, state: "Done" }), "admin").note).toEqual({
      title: "A standing approval covers this run.",
      subtitle: "Runs the db-backup runbook under the standing approval that alice signed. " +
        "Nobody needs to decide. It ran." });
    expect(decisionGate(testDetail({ ...runbook, state: "Applying",
      tier_rule: "runbook-definition" }, { approvals: [testApproval("alice")] }), "admin").note)
      .toEqual({ title: "This run was approved.", subtitle: "Approved by alice. It runs now." });
  });

  it("says that a work item without layers does not need approval, in each state", () => {
    for (const state of ["Detected", "Drafting", "Done", "Failed"]) {
      for (const layers of [[], null]) {
        const gate = decisionGate(testDetail({ state, kind: "debug-session", layers }), "admin");
        expect(gate.open).toEqual([]);
        expect(gate.form).toBe("hidden");
        expect(gate.note).toEqual({ title: "This work item does not need approval.",
          subtitle: "It changes no layer of the environment, so there is nothing to decide." });
      }
    }
  });
});

const AT = "2026-11-21T02:10:00.000Z";

function outcome(state: string, from: string, by = "orchestrator", reason = ""): Outcome {
  return { state, from, by, reason, at: AT };
}

function decided(state: string, change: Partial<WorkItemDetail>): WorkItemDetail {
  return testDetail({ state }, { approvals: [testApproval("alice")], ...change });
}

const APPLY_FAILED = outcome("Failed", "Applying", "runner", "the apply of 20-cluster failed");
const PLAN_FAILED = outcome("Failed", "Drafting", "runner", "the plan of 20-cluster failed");
const APPLIED = testJob({ kind: "apply", status: "succeeded", ended_at: AT });
const RUNS_AGAIN = { possible: true, roles: ["admin" as const] };
const CANNOT_RUN_AGAIN = { possible: false, reason: "it failed in its verification",
  roles: ["admin" as const] };
const VERIFIES_AGAIN = { possible: true, roles: ["approver" as const, "admin" as const] };

describe("the note after the decision", () => {
  const cases: [string, WorkItemDetail, string, string][] = [
    ["approved, before the apply",
      decided("Approved", { outcome: outcome("Approved", "AwaitingApproval", "alice") }),
      "This work item has been approved.", "Approved by alice. It applies now."],
    ["approved and applying",
      decided("Applying", { outcome: outcome("Applying", "Approved") }),
      "This work item has been approved.", "Approved by alice. It applies now."],
    ["approved and verifying",
      decided("Verifying", { outcome: outcome("Verifying", "Applying") }),
      "This work item has been approved.",
      "Approved by alice. It was applied. The verification runs now."],
    ["approved and done",
      decided("Done", { outcome: outcome("Done", "Verifying", "orchestrator", "verified") }),
      "This work item has been approved.", "Approved by alice. It was applied and verified."],
    ["done because the plans change nothing",
      testDetail({ state: "Done" }, { outcome: outcome("Done", "Planned", "orchestrator",
        "the plans change nothing") }),
      "This work item needed no approval.", "Its plans change nothing, so nothing was applied."],
    ["approved, then failed in the apply",
      decided("Failed", { outcome: APPLY_FAILED, run_again: RUNS_AGAIN }),
      "This work item was approved, then it failed.",
      "Approved by alice. It failed during Applying: the apply of 20-cluster failed. To try " +
        "again, use Run again at the top of the page."],
    ["approved, then failed, and already run again",
      decided("Failed", { outcome: APPLY_FAILED, run_again: CANNOT_RUN_AGAIN,
        links: { retried_by: "WI-0002", rolled_back_by: "", superseded_by: "" } }),
      "This work item was approved, then it failed.",
      "Approved by alice. It failed during Applying: the apply of 20-cluster failed. It runs " +
        "again as WI-0002."],
    ["approved, then failed in the verification",
      decided("Failed", { outcome: outcome("Failed", "Verifying", "verifier",
        "the health check failed."), run_again: CANNOT_RUN_AGAIN }),
      "This work item was approved, then it failed.",
      "Approved by alice. It failed during Verifying: the health check failed. The top of the " +
        "page says what to do next."],
    ["approved, then failed in the verification, which can run again",
      decided("Failed", { outcome: outcome("Failed", "Verifying", "verifier",
        "the address of the application gave no answer"), run_again: CANNOT_RUN_AGAIN,
      verify_again: VERIFIES_AGAIN }),
      "This work item was approved, then it failed.",
      "Approved by alice. It failed during Verifying: the address of the application gave no " +
        "answer. To check it again, use Verify again at the top of the page."],
    ["failed in the plan, before any approval",
      testDetail({ state: "Failed" }, { outcome: PLAN_FAILED, run_again: RUNS_AGAIN }),
      "The plan failed. No decision is possible.",
      "It failed during Drafting: the plan of 20-cluster failed. To try again, use Run again " +
        "at the top of the page."],
    ["failed in a new plan after an older plan was approved",
      decided("Failed", { outcome: outcome("Failed", "Planned", "runner", "the plan failed"),
        run_again: RUNS_AGAIN }),
      "The plan failed. No decision is possible.",
      "It failed during Planned: the plan failed. To try again, use Run again at the top of " +
        "the page."],
    ["failed while it waited for a decision",
      testDetail({ state: "Failed" }, { outcome: outcome("Failed", "AwaitingApproval", "forge",
        "the pull request was closed"), run_again: CANNOT_RUN_AGAIN }),
      "This work item failed before a decision. No decision is possible.",
      "It failed during Awaiting approval: the pull request was closed. The top of the page " +
        "says what to do next."],
    ["failed with no recorded change of state",
      testDetail({ state: "Failed" }, { outcome: outcome("Failed", "", "", "") }),
      "This work item failed before a decision. No decision is possible.",
      "It failed. The top of the page says what to do next."],
    ["approved, then rolled back",
      decided("RolledBack", { outcome: outcome("RolledBack", "Verifying", "orchestrator",
        "the canary check failed"),
      links: { retried_by: "", rolled_back_by: "WI-0003", superseded_by: "" } }),
      "This work item was approved, then rolled back.",
      "Approved by alice. It was applied, but the verification failed. The change was rolled " +
        "back. The top of the page says what to do next."],
    ["rejected",
      testDetail({ state: "Rejected" }, { approvals: [testApproval("bob", "reject")],
        outcome: outcome("Rejected", "AwaitingApproval", "bob", "") }),
      "This work item was rejected.", "Rejected by bob. Nothing was applied."],
    ["rejected, with the comment of the person",
      testDetail({ state: "Rejected" }, { approvals: [{ ...testApproval("bob", "reject"),
        comment: "not this week." }],
      outcome: outcome("Rejected", "AwaitingApproval", "bob", "not this week.") }),
      "This work item was rejected.", "Rejected by bob: not this week. Nothing was applied."],
    ["rejected, with no recorded decision",
      testDetail({ state: "Rejected" }, { outcome: outcome("Rejected", "AwaitingApproval",
        "alice", "not now") }),
      "This work item was rejected.", "Rejected by alice: not now. Nothing was applied."],
    ["approved, then rejected while it waited for its window",
      testDetail({ state: "Rejected" }, { approvals: [testApproval("alice"),
        { ...testApproval("bob", "reject"), comment: "not this week" }],
      outcome: outcome("Rejected", "Scheduled", "bob", "not this week") }),
      "This work item was approved, then rejected.",
      "Approved by alice. Rejected by bob: not this week. The apply did not start. Nothing " +
        "was applied."],
    ["rejected after an apply that stopped for a new plan",
      testDetail({ state: "Rejected" }, { approvals: [testApproval("alice"),
        { ...testApproval("bob", "reject"), comment: "not now" }], jobs: [APPLIED],
      outcome: outcome("Rejected", "AwaitingApproval", "bob", "not now") }),
      "This work item was rejected.",
      "Rejected by bob: not now. The layers that were applied before stay applied."],
    ["approved again, then rejected while it waited, after an earlier apply",
      testDetail({ state: "Rejected" }, { approvals: [testApproval("alice"),
        { ...testApproval("bob", "reject"), comment: "not now" }],
      jobs: [APPLIED, testJob({ kind: "apply", layer: "20-cluster", status: "failed",
        ended_at: AT })],
      outcome: outcome("Rejected", "Scheduled", "bob", "not now") }),
      "This work item was approved, then rejected.",
      "Approved by alice. Rejected by bob: not now. The apply did not start. The layers that " +
        "were applied before stay applied."],
    ["rejected after an apply that failed",
      testDetail({ state: "Rejected" }, { approvals: [testApproval("bob", "reject")],
        jobs: [testJob({ kind: "apply", status: "failed", ended_at: AT })],
        outcome: outcome("Rejected", "AwaitingApproval", "bob", "") }),
      "This work item was rejected.", "Rejected by bob."],
    ["changes requested by a person",
      testDetail({ state: "ChangesRequested" }, { approvals: [{
        ...testApproval("carol", "request_changes"), comment: "pin the version" }],
      outcome: outcome("ChangesRequested", "AwaitingApproval", "carol", "pin the version"),
      run_again: RUNS_AGAIN }),
      "Changes were requested.",
      "Requested by carol: pin the version. Nothing was applied. To try again, use Run again " +
        "at the top of the page."],
    ["changes requested by the forge, after an apply that stopped for a new plan",
      testDetail({ state: "ChangesRequested" }, { jobs: [APPLIED],
        outcome: outcome("ChangesRequested", "Planned", "forge",
          "bring pull request #3 up to date with main: conflict"),
        run_again: CANNOT_RUN_AGAIN }),
      "Changes were requested.",
      "Requested by forge: bring pull request #3 up to date with main: conflict. The layers " +
        "that were applied before stay applied. The top of the page says what to do next."],
    ["a rollback that applies",
      testDetail({ state: "Applying", kind: "rollback", rollback_of: "WI-0001" }),
      "This rollback needs no new approval.", "The approval of WI-0001 covers it. It applies now."],
    ["a rollback that is done",
      testDetail({ state: "Done", kind: "rollback", rollback_of: "WI-0001" },
        { outcome: outcome("Done", "Applying", "orchestrator", "rollback verified") }),
      "This rollback needs no new approval.",
      "The approval of WI-0001 covers it. It was applied and verified."],
    ["a rollback that failed",
      testDetail({ state: "Failed", kind: "rollback", rollback_of: "WI-0001" },
        { outcome: APPLY_FAILED }),
      "This rollback needs no new approval.",
      "The approval of WI-0001 covers it. It failed during Applying: the apply of 20-cluster " +
        "failed. The top of the page says what to do next."],
  ];

  it.each(cases)("says what happened to a work item that was %s", (_name, detail, title,
    subtitle) => {
    const gate = decisionGate(detail, "admin");
    expect(gate.open).toEqual([]);
    expect(gate.form).toBe("hidden");
    expect(gate.note).toEqual({ title, subtitle });
  });

  it("never says that a work item no longer waits, or that the server refuses", () => {
    const states = ["Detected", "Drafting", "Planned", "AwaitingApproval", "ChangesRequested",
      "Approved", "Scheduled", "Applying", "Verifying", "Done", "Failed", "RolledBack",
      "Rejected", "NeedsHuman", "Superseded"];
    const histories: Partial<WorkItemDetail>[] = [{}, { approvals: [testApproval("alice")] },
      { outcome: APPLY_FAILED }, { outcome: PLAN_FAILED }];
    for (const state of states) {
      for (const history of histories) {
        const note = decisionGate(testDetail({ state }, history), "admin").note;
        const text = `${note?.title ?? ""} ${note?.subtitle ?? ""}`;
        expect(text).not.toMatch(/no longer waits|refuses a decision|^State: |Approved by \./);
      }
    }
  });
});

function approval(approver: string, hashes: Record<string, string>,
  decision = "approve"): Approval {
  return { ...testApproval(approver, decision), plan_hashes: hashes };
}

describe("approvedBy", () => {
  it("is empty with no approval", () => {
    expect(approvedBy([])).toEqual([]);
    expect(approvedBy([approval("dave", {}, "reject")])).toEqual([]);
  });

  it("names each approver of the newest approved plan once, in the order of the approvals", () => {
    const approvals = [approval("alice", { "10-network": "old" }),
      approval("bob", { "10-network": "new", "20-cluster": "x" }),
      approval("carol", { "20-cluster": "x", "10-network": "new" }),
      approval("bob", { "10-network": "new", "20-cluster": "x" }),
      approval("dave", { "10-network": "new", "20-cluster": "x" }, "reject")];
    expect(approvedBy(approvals)).toEqual(["bob", "carol"]);
  });

  it("does not count an approval of an older commit", () => {
    const approvals = [{ ...approval("alice", {}), commit: "older" }, approval("bob", {})];
    expect(approvedBy(approvals)).toEqual(["bob"]);
  });
});

describe("shownApprovers", () => {
  const approvals = [testApproval("alice")];

  it("shows the approvers of the current plan until the work item goes on to its apply", () => {
    expect(shownApprovers(testDetail({ state: "AwaitingApproval" },
      { approvals, valid_approvers: ["carol"] }))).toEqual(["carol"]);
    expect(shownApprovers(testDetail({ state: "Planned" }, { approvals,
      valid_approvers: [] }))).toEqual([]);
  });

  it("shows who approved the work item after its apply started", () => {
    for (const [state, from] of [["Applying", "Approved"], ["Verifying", "Applying"],
      ["Done", "Verifying"], ["Failed", "Applying"], ["RolledBack", "Verifying"],
      ["Rejected", "Scheduled"]] as const) {
      expect(shownApprovers(testDetail({ state }, { approvals,
        valid_approvers: [], outcome: outcome(state, from) }))).toEqual(["alice"]);
    }
  });

  it("does not show an approval of an older plan after the work item stopped", () => {
    for (const [state, from] of [["Failed", "Planned"], ["Rejected", "AwaitingApproval"],
      ["ChangesRequested", "AwaitingApproval"], ["Done", "Planned"]] as const) {
      expect(shownApprovers(testDetail({ state }, { approvals,
        valid_approvers: [], outcome: outcome(state, from) }))).toEqual([]);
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
      links: { retried_by: "WI-0002", rolled_back_by: "", superseded_by: "" },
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

  it("offers Verify again and a debug session for a work item that failed in the " +
    "verification", () => {
    const step = nextStep(testDetail({ state: "Failed" }, {
      outcome: { ...FAILED, from: "Verifying", by: "verifier",
        reason: "the address of the application gave no answer for 10 minutes" },
      run_again: { possible: false, reason: "every layer of WI-0001 was applied", roles: [] },
      verify_again: VERIFIES_AGAIN }));
    expect(step.kind).toBe("error");
    expect(step.action).toBe("verify-again");
    expect(step.alternative).toBe("debug-session");
    expect(step.happened).toContain("gave no answer for 10 minutes");
    expect(step.next).toBe("Every layer was applied. Verify again checks the application " +
      "again, without a new plan or apply. When it passes, this work item is done. To find " +
      "the cause first, open a debug session. It reads the environment and changes nothing.");
  });

  it("links the later work that stops a verify again, and offers a debug session", () => {
    const later = "WI-0004 came after WI-0001 and applied layer 50-app of local, so a " +
      "verification now would check that later work. Open WI-0004 instead";
    const step = nextStep(testDetail({ state: "Failed" }, {
      outcome: { ...FAILED, from: "Verifying", by: "verifier" },
      run_again: { possible: false, reason: "every layer of WI-0001 was applied. Find the " +
        "cause with a debug session", roles: [] },
      verify_again: { possible: false, reason: later, blocker: "WI-0004",
        roles: ["approver", "admin"] } }));
    expect(step.action).toBe("debug-session");
    expect(step.alternative).toBeUndefined();
    expect(step.link?.to).toBe("/work/WI-0004");
    expect(step.next).toBe("Every layer of WI-0001 was applied. Find the cause with a debug " +
      `session. ${later}.`);
  });

  it("offers Run again for a failed run of a runbook", () => {
    const step = nextStep(testDetail({ state: "Failed", kind: "runbook:db-backup", layers: [] },
      { outcome: FAILED, run_again: { possible: true, roles: ["approver", "admin"] } }));
    expect(step.action).toBe("run-again");
    expect(step.next).toMatch(/^Run again starts the runbook again with the same inputs/);
  });

  it("says why a run of a runbook cannot run again and links the runbooks", () => {
    const step = nextStep(testDetail({ state: "Failed", kind: "runbook:db-backup", layers: [] },
      { outcome: FAILED, run_again: { possible: false, roles: ["approver", "admin"],
        reason: "WI-0001 has no record of the inputs of its run. Start the runbook on the " +
          "Runbooks page" } }));
    expect(step.action).toBeUndefined();
    expect(step.next).toBe("WI-0001 has no record of the inputs of its run. Start the " +
      "runbook on the Runbooks page.");
    expect(step.link?.to).toBe("/runbooks");
  });

  it("says what a run of a runbook does, and where to run a rejected one again", () => {
    const runbook = { kind: "runbook:restart-component", layers: [] };
    expect(nextStep(testDetail({ ...runbook, state: "Applying" })).title)
      .toBe("The runbook runs.");
    const rejected = nextStep(testDetail({ ...runbook, state: "Rejected" }, {
      outcome: { ...FAILED, state: "Rejected", by: "alice", reason: "not now" } }));
    expect(rejected.next).toBe("Nothing runs. To run it later, start it again on the " +
      "Runbooks page.");
    expect(rejected.link?.to).toBe("/runbooks");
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
      links: { retried_by: "", rolled_back_by: "WI-0003", superseded_by: "" } }));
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

  it("offers the actions of an incident that needs a human, and says who escalated it", () => {
    const step = nextStep(testDetail({ state: "NeedsHuman", kind: "incident", layers: [] }, {
      outcome: { state: "NeedsHuman", from: "Drafting", by: "investigator",
        reason: "no routine runbook mitigates it", at: AT } }));
    expect(step.kind).toBe("warning");
    expect(step.title).toBe("This incident needs a human decision.");
    expect(step.happened).toMatch(/^Needs a human by investigator at .*, during Drafting: no /);
    expect(step.next).toMatch(/^Resolve it with a note when nothing more is needed\./);
    expect(step.incident).toBe(true);
    expect(step.action).toBeUndefined();
  });

  it("says which later work superseded a failed work item and links it", () => {
    const failure = { seq: 4, ts: AT, wall_ts: AT, type: "workitem.state_changed",
      actor: "verifier", summary: "", prev_hash: "", hash: "",
      data: { from: "Verifying", to: "Failed", reason: "check ready got no answer" } };
    const step = nextStep(testDetail({ state: "Superseded" }, {
      events: [failure],
      links: { retried_by: "", rolled_back_by: "", superseded_by: "WI-0009" },
      outcome: outcome("Superseded", "Failed", "orchestrator", "WI-0009 ended Done: its " +
        "verification checked the whole environment after it applied 40-platform") }));
    expect(step.kind).toBe("info");
    expect(step.title).toBe("Superseded by WI-0009.");
    expect(step.happened).toBe("WI-0009 ended Done: its verification checked the whole " +
      "environment after it applied 40-platform.");
    expect(step.next).toBe("This work item failed before: check ready got no answer. Its " +
      "failure needs no attention. Nothing more to do.");
    expect(step.link).toEqual({ to: "/work/WI-0009", label: "Open WI-0009" });
    expect(step.action).toBeUndefined();
    expect(decisionGate(testDetail({ state: "Superseded" }, {
      links: { retried_by: "", rolled_back_by: "", superseded_by: "WI-0009" } }), "admin").note)
      .toEqual({ title: "This work item was superseded.",
        subtitle: "WI-0009 ended Done later, and its verification checked the whole " +
          "environment. Nothing is left to decide." });
  });

  it("says which newer update superseded an update that waited, and links it", () => {
    const detail = testDetail({ state: "Superseded", kind: "platform-update" }, {
      links: { retried_by: "", rolled_back_by: "", superseded_by: "WI-0014" },
      outcome: outcome("Superseded", "AwaitingApproval", "orchestrator", "WI-0014 updates " +
        "the platform code to a newer release, which has the changes of this one. Pull " +
        "request #7 is closed") });
    const step = nextStep(detail);
    expect(step.title).toBe("Superseded by WI-0014.");
    expect(step.happened).toBe("WI-0014 updates the platform code to a newer release, which " +
      "has the changes of this one. Pull request #7 is closed.");
    expect(step.next).toBe("Nothing of this work item was applied, and its pull request is " +
      "closed. The newer work item brings its changes. Nothing more to do here.");
    expect(step.link).toEqual({ to: "/work/WI-0014", label: "Open WI-0014" });
    expect(step.action).toBeUndefined();
    const gate = decisionGate(detail, "admin");
    expect(gate.open).toEqual([]);
    expect(gate.form).toBe("hidden");
    expect(gate.note).toEqual({ title: "This work item was superseded.",
      subtitle: "WI-0014 brings a newer release of the platform code, with the changes of " +
        "this one. Nothing is left to decide." });
  });

  it("says why the verification failed when the core refused the rollback", () => {
    const refusal = "release 3.5.0 of Harbor changed the database schema; the control plane " +
      "does not roll back; restore the backup from before the apply (T3) or fix forward";
    const refused = { seq: 9, ts: AT, wall_ts: AT, type: "rollback.refused",
      actor: "orchestrator", summary: `Rollback refused: ${refusal}`, prev_hash: "", hash: "",
      data: { reason: refusal, verify_reason: "the canary check failed" } };
    const failed = testDetail({ state: "Failed", kind: "app-upgrade" }, { events: [refused],
      outcome: outcome("Failed", "Verifying", "orchestrator", refusal),
      verify_again: VERIFIES_AGAIN });
    const step = nextStep(failed);
    expect(step.kind).toBe("error");
    expect(step.title).toBe("The verification failed. The change was not rolled back.");
    expect(step.happened).toMatch(new RegExp("^The verification failed: the canary check " +
      "failed\\. Failed by orchestrator at .*, during Verifying: release 3\\.5\\.0 of Harbor " +
      "changed the database schema; the control plane does not roll back; restore the " +
      "backup from before the apply \\(T3\\) or fix forward$"));
    expect(step.action).toBe("verify-again");

    const again = { ...failed, outcome: outcome("Failed", "Verifying", "verifier",
      "the canary check failed again") };
    expect(nextStep(again).title).toBe("This work item failed.");
    expect(nextStep(again).happened).not.toContain("not rolled back");
  });

  it("says that the plan guard refused a plan", () => {
    const reason = "the plan guard refused the plan of layer 10-network: aws_vpc.shared " +
      "belongs to another environment";
    const step = nextStep(testDetail({ state: "Failed" }, {
      outcome: outcome("Failed", "Drafting", "policy", reason), run_again: CANNOT_RUN_AGAIN }));
    expect(step.title).toBe("This work item failed.");
    expect(step.happened).toMatch(/^Failed by policy at .*, during Drafting: the plan guard /);
    expect(step.happened).toContain("aws_vpc.shared belongs to another environment");
  });

  it("has a note of its own for every state of the core", () => {
    for (const state of STATES) {
      const detail = testDetail({ state }, {
        outcome: outcome(state, "Applying", "orchestrator", "a reason") });
      expect(nextStep(detail).title, state).not.toBe("");
      expect(decisionGate(detail, "admin").note?.title ?? "", state).not.toMatch(/^State: /);
    }
  });

  it("says what the investigator tried and why it did not help", () => {
    const step = nextStep(testDetail({ state: "NeedsHuman", kind: "incident", layers: [] }, {
      outcome: { state: "NeedsHuman", from: "Drafting", by: "investigator",
        reason: "tried the mitigation runbook restart-component on api (WI-0002); it did not " +
          "help: the error rate did not return to zero in 90 s. A person decides the next step",
        at: AT } }));
    expect(step.title).toBe("This incident needs a human decision.");
    expect(step.happened).toContain("tried the mitigation runbook restart-component on api " +
      "(WI-0002); it did not help: the error rate did not return to zero in 90 s");
    expect(step.incident).toBe(true);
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
