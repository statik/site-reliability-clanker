// @vitest-environment happy-dom
import { act } from "react";
import type { ReactNode } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Role, User, WorkItemDetail } from "@/api/types";
import { Decide } from "@/pages/workitem/Decide";
import { NextStep } from "@/pages/workitem/NextStep";
import { MOVING_POLL_MS, WorkItemPage } from "@/pages/workitem/WorkItemPage";
import { testApproval, testDetail, testJob, testPlan } from "@/pages/workitem/testDetail";

const client = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }));
const session = vi.hoisted(() => ({ user: null as unknown }));

vi.mock("@/api/client", () => ({
  apiGet: client.get,
  apiPost: client.post,
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: session.user, users: [], userName: "carol", asOf: null }),
}));
// No live event ever arrives, as behind a proxy that holds the event stream.
vi.mock("@/state/live", () => ({ useLive: () => ({ connected: false,
  subscribe: () => () => undefined }) }));
vi.mock("@/state/clock", () => ({ useServerNow: () => new Date("2026-11-21T02:05:00Z") }));

function person(role: Role): User {
  return { name: role, display: `The ${role}`, role, email: `${role}@example.com`,
    last_seen: "", self_declared: false };
}

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  session.user = person("admin");
  client.get.mockReset();
  client.post.mockReset();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

function show(node: ReactNode, path = "/work/WI-0001"): void {
  act(() => root.render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/work/:id" element={node} />
        <Route path="/work/WI-0002" element={<p>Page of WI-0002</p>} />
      </Routes>
    </MemoryRouter>));
}

function button(label: string): HTMLButtonElement {
  const found = [...host.querySelectorAll("button")]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`the page has no button ${label}`);
  }
  return found;
}

const DECISIONS = ["Approve", "Approve and schedule", "Request changes", "Reject"];

function enabled(): string[] {
  return DECISIONS.filter((label) => !button(label).disabled);
}

const FIELDS = ["decision-comment", "decision-schedule"];

/** The fields and the buttons of the decision form that the page shows. */
function formParts(): string[] {
  const labels = [...host.querySelectorAll("button")].map((found) => found.textContent?.trim());
  return [...FIELDS.filter((id) => host.querySelector(`#${id}`) !== null),
    ...DECISIONS.filter((label) => labels.includes(label))];
}

function fieldsEnabled(): string[] {
  return FIELDS.filter((id) => {
    const found = host.querySelector(`#${id}`);
    if (!(found instanceof HTMLTextAreaElement || found instanceof HTMLInputElement)) {
      throw new Error(`the page has no field ${id}`);
    }
    return !found.disabled;
  });
}

const DEFERRED = { ...testDetail().work_item.explanation,
  if_deferred: "The certificate expires on Friday." };

describe("the decision buttons", () => {
  it("are shown but off while the plan runs, and the page says why", () => {
    show(<Decide detail={testDetail({ state: "Detected" }, { jobs: [testJob()] })}
      onDecided={() => undefined} />);
    expect(formParts()).toEqual([...FIELDS, ...DECISIONS]);
    expect(enabled()).toEqual([]);
    expect(fieldsEnabled()).toEqual([]);
    expect(host.textContent).toContain("The plan is still running.");
    expect(host.textContent).toContain("Job 7 plans 10-network now.");
    expect(host.textContent).toContain("number of approvers, is set when the plan is saved");
    expect(host.textContent).not.toContain("Policy requires no approver");
  });

  it("are on while the work item waits for approval", () => {
    show(<Decide detail={testDetail({ state: "AwaitingApproval", explanation: DEFERRED })}
      onDecided={() => undefined} />);
    expect(enabled()).toEqual(DECISIONS);
    expect(fieldsEnabled()).toEqual(FIELDS);
    expect(host.textContent).toContain("If you leave it: The certificate expires on Friday.");
  });

  it("stay on and warn when the IAM simulator refuses a call of the apply", () => {
    const refused = testPlan("10-network");
    refused.rehearsal = { role: "applier-10-network", calls: 3, refusals: [{
      action: "ec2:CreateVpc", resource: "arn:aws:ec2:eu-west-1:111122223333:vpc/*",
      by: "a service control policy of the organization",
      text: "This apply would be refused: ec2:CreateVpc" }] };
    show(<Decide detail={testDetail({ state: "AwaitingApproval" }, { plans: [refused] })}
      onDecided={() => undefined} />);
    expect(enabled()).toEqual(DECISIONS);
    expect(host.textContent).toContain("The IAM simulator says this apply would be refused.");
  });

  it("are shown but off for a viewer while the work item waits for approval", () => {
    session.user = person("viewer");
    show(<Decide detail={testDetail({ state: "AwaitingApproval" })}
      onDecided={() => undefined} />);
    expect(formParts()).toEqual([...FIELDS, ...DECISIONS]);
    expect(enabled()).toEqual([]);
    expect(fieldsEnabled()).toEqual([]);
    expect(host.textContent).toContain("Only an approver or an admin can decide.");
  });

  it("leave only Reject on while the work item waits for its window", () => {
    show(<Decide detail={testDetail({ state: "Scheduled",
      scheduled_for: "2026-11-22T02:00:00.000Z" })} onDecided={() => undefined} />);
    expect(enabled()).toEqual(["Reject"]);
    expect(fieldsEnabled()).toEqual(FIELDS);
  });

  it("are hidden after the approval, and the page says who approved and what runs now", () => {
    // A layer that is planned at apply time adds a plan, so no approval covers the current
    // plans: valid_approvers is empty while the approved change applies.
    show(<Decide detail={testDetail({ state: "Applying", tier: "T2" }, {
      approvals: [testApproval("alice")], valid_approvers: [],
      outcome: { state: "Applying", from: "Approved", by: "orchestrator",
        reason: "apply started", at: "2026-11-21T02:06:00.000Z" } })}
    onDecided={() => undefined} />);
    expect(formParts()).toEqual([]);
    expect(host.textContent).toContain("This work item has been approved.");
    expect(host.textContent).toContain("Approved by alice. It applies now.");
    expect(host.textContent).toContain("1 of 1 approvers");
    expect(host.textContent).not.toContain("No approver yet");
    expect(host.textContent).not.toContain("no longer waits");
  });

  it("are on while the work item waits, and only the current plan's approvers count", () => {
    show(<Decide detail={testDetail({ state: "AwaitingApproval", tier: "T2" }, {
      approvers_required: 2, approvals: [testApproval("alice")], valid_approvers: [] })}
    onDecided={() => undefined} />);
    expect(enabled()).toEqual(DECISIONS);
    expect(host.textContent).toContain("0 of 2 approvers");
    expect(host.textContent).toContain("No approver yet");
  });

  it("are hidden for a work item that failed after the approval, and offer Run again", () => {
    show(<Decide detail={testDetail({ state: "Failed" }, {
      approvals: [testApproval("alice")], ...FAILED })} onDecided={() => undefined} />);
    expect(formParts()).toEqual([]);
    expect(host.textContent).toContain("This work item was approved, then it failed.");
    expect(host.textContent).toContain("To try again, use Run again at the top of the page.");
  });
});

describe("the decision of a run of a runbook", () => {
  it("leaves the person who asked for it only Reject", () => {
    session.user = person("admin");
    show(<Decide detail={testDetail({ state: "AwaitingApproval",
      kind: "runbook:restart-component", layers: [] },
    { requester: { name: "admin", may_approve: false } })} onDecided={() => undefined} />);
    expect(enabled()).toEqual(["Reject"]);
    expect(host.textContent).toContain("You asked for this run.");
  });
});

describe("the decision form", () => {
  it.each([
    ["in Applying", { state: "Applying" }, "This work item has been approved."],
    ["in Done", { state: "Done" }, "This work item has been approved."],
    ["in Failed", { state: "Failed" },
      "This work item failed before a decision. No decision is possible."],
    ["in RolledBack", { state: "RolledBack" }, "This work item was approved, then rolled back."],
    ["in Rejected", { state: "Rejected" }, "This work item was rejected."],
    ["in ChangesRequested", { state: "ChangesRequested" }, "Changes were requested."],
    ["without layers", { state: "Detected", kind: "debug-session", layers: [] },
      "This work item does not need approval."],
  ])("is hidden for a work item %s, with only the approvers and the note", (_name, item,
    title) => {
    show(<Decide detail={testDetail({ tier: "T2", explanation: DEFERRED, ...item })}
      onDecided={() => undefined} />);
    expect(formParts()).toEqual([]);
    expect(host.textContent).toContain(title);
    expect(host.textContent).toContain("approvers");
    expect(host.textContent).not.toContain("If you leave it");
  });

  it("keeps the confirmation of a decision when it hides", async () => {
    client.post.mockResolvedValue({ ...testDetail().work_item, state: "Approved" });
    const onDecided = vi.fn();
    show(<Decide detail={testDetail({ state: "AwaitingApproval" })} onDecided={onDecided} />);
    act(() => button("Approve").click());
    const confirm = [...document.querySelectorAll(".cds--modal button")]
      .find((found) => found.textContent?.trim() === "Approve");
    if (!(confirm instanceof HTMLButtonElement)) {
      throw new Error("the confirmation has no button Approve");
    }
    await act(async () => {
      confirm.click();
    });
    expect(onDecided).toHaveBeenCalledOnce();
    show(<Decide detail={testDetail({ state: "Approved", tier: "T2" })}
      onDecided={onDecided} />);
    expect(formParts()).toEqual([]);
    expect(host.textContent).toContain("Recorded: Approve. State: Approved.");
  });
});

const FAILED: Partial<WorkItemDetail> = {
  outcome: { state: "Failed", from: "Applying", by: "runner",
    reason: "the apply of 20-cluster failed", at: "2026-11-21T02:10:00.000Z" },
  run_again: { possible: true, roles: ["admin"] },
};

describe("run again", () => {
  it("opens the new work item that the server made", async () => {
    client.post.mockResolvedValue({ ...testDetail().work_item, id: "WI-0002",
      retry_of: "WI-0001" });
    show(<NextStep onChanged={vi.fn()} detail={testDetail({ state: "Failed" }, FAILED)} />);
    expect(host.textContent).toContain("Failed by runner");
    await act(async () => {
      button("Run again").click();
    });
    expect(client.post).toHaveBeenCalledWith("/work-items/WI-0001/run-again", {});
    expect(host.textContent).toContain("Page of WI-0002");
  });

  it("is off for a role that may not run the work item again, and says why", () => {
    session.user = person("approver");
    show(<NextStep onChanged={vi.fn()} detail={testDetail({ state: "Failed" }, FAILED)} />);
    expect(button("Run again").disabled).toBe(true);
    expect(host.textContent).toContain("You have the role approver. This needs the role admin.");
  });

  it("shows the refusal of the server", async () => {
    client.post.mockRejectedValue(new Error("WI-0004 is open (state Detected)"));
    show(<NextStep onChanged={vi.fn()} detail={testDetail({ state: "Failed" }, FAILED)} />);
    await act(async () => {
      button("Run again").click();
    });
    expect(host.textContent).toContain("WI-0004 is open (state Detected)");
  });
});

const VERIFY_FAILED: Partial<WorkItemDetail> = {
  outcome: { state: "Failed", from: "Verifying", by: "verifier",
    reason: "the address of the application gave no answer for 10 minutes",
    at: "2026-11-21T02:10:00.000Z" },
  run_again: { possible: false, reason: "every layer of WI-0001 was applied", roles: ["admin"] },
  verify_again: { possible: true, roles: ["approver", "admin"] },
};

describe("verify again", () => {
  it("verifies the work item again and loads its page again", async () => {
    client.post.mockResolvedValue({ ...testDetail().work_item, state: "Verifying" });
    const onChanged = vi.fn();
    session.user = person("approver");
    show(<NextStep onChanged={onChanged} detail={testDetail({ state: "Failed" },
      VERIFY_FAILED)} />);
    expect(host.textContent).toContain("Verify again checks the application again");
    expect(button("Open a debug session").disabled).toBe(false);
    await act(async () => {
      button("Verify again").click();
    });
    expect(client.post).toHaveBeenCalledWith("/work-items/WI-0001/verify-again", {});
    expect(onChanged).toHaveBeenCalledOnce();
    expect(host.textContent).not.toContain("Page of WI-0002");
  });

  it("is off for a viewer, and says why", () => {
    session.user = person("viewer");
    show(<NextStep onChanged={vi.fn()} detail={testDetail({ state: "Failed" },
      VERIFY_FAILED)} />);
    expect(button("Verify again").disabled).toBe(true);
    expect(host.textContent).toContain("You have the role viewer. This needs the role " +
      "approver or admin.");
  });

  it("shows the refusal of the server", async () => {
    client.post.mockRejectedValue(new Error("WI-0004 came after WI-0001"));
    show(<NextStep onChanged={vi.fn()} detail={testDetail({ state: "Failed" },
      VERIFY_FAILED)} />);
    await act(async () => {
      button("Verify again").click();
    });
    expect(host.textContent).toContain("Verify again: the server refused.");
    expect(host.textContent).toContain("WI-0004 came after WI-0001");
  });
});

describe("a debug session from a rolled-back work item", () => {
  it("opens a session for the environment and then its work item", async () => {
    client.post.mockResolvedValue({ ...testDetail().work_item, id: "WI-0002",
      kind: "debug-session" });
    show(<NextStep onChanged={vi.fn()} detail={testDetail({ state: "RolledBack",
      kind: "app-upgrade" }, {
      outcome: { state: "RolledBack", from: "Verifying", by: "orchestrator",
        reason: "the canary check failed", at: "2026-11-21T02:10:00.000Z" } })} />);
    await act(async () => {
      button("Open a debug session").click();
    });
    expect(client.post).toHaveBeenCalledWith("/debug-sessions",
      { env: "local", reason: "why WI-0001 ended rolled back" });
    expect(host.textContent).toContain("Page of WI-0002");
  });

  it("is off for a viewer, and says why", () => {
    session.user = person("viewer");
    show(<NextStep onChanged={vi.fn()}
      detail={testDetail({ state: "RolledBack", kind: "app-upgrade" })} />);
    expect(button("Open a debug session").disabled).toBe(true);
    expect(host.textContent).toContain("This needs the role approver or admin.");
  });
});

describe("a superseded work item", () => {
  it("names the later work, links it, and offers no action", async () => {
    show(<NextStep onChanged={vi.fn()} detail={testDetail({ state: "Superseded" }, {
      links: { retried_by: "", rolled_back_by: "", superseded_by: "WI-0002" },
      outcome: { state: "Superseded", from: "Failed", by: "orchestrator",
        reason: "WI-0002 ended Done: its verification checked the whole environment after " +
          "it applied 40-platform", at: "2026-11-21T02:10:00.000Z" } })} />);
    expect(host.textContent).toContain("Superseded by WI-0002.");
    expect(host.textContent).toContain("after it applied 40-platform.");
    expect(host.textContent).toContain("Its failure needs no attention.");
    expect(host.querySelectorAll("button")).toHaveLength(0);
    const link = host.querySelector("a[href='/work/WI-0002']");
    expect(link?.textContent).toBe("Open WI-0002");
    await act(async () => {
      link?.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    });
    expect(host.textContent).toContain("Page of WI-0002");
  });
});

describe("the work item page", () => {
  it("turns Approve on when the plan ends, without a live event or a reload", async () => {
    vi.useFakeTimers();
    let current = testDetail({ state: "Detected" }, { jobs: [testJob()] });
    client.get.mockImplementation((path: string) =>
      Promise.resolve(path === "/work-items/WI-0001" ? current : []));
    show(<WorkItemPage />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(button("Approve").disabled).toBe(true);
    current = testDetail({ state: "AwaitingApproval" });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(MOVING_POLL_MS);
    });
    expect(button("Approve").disabled).toBe(false);
    const loads = client.get.mock.calls.filter(([path]) => path === "/work-items/WI-0001").length;
    // A work item that waits for a person does not move by itself: the timer stops.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(MOVING_POLL_MS * 3);
    });
    expect(client.get.mock.calls.filter(([path]) => path === "/work-items/WI-0001").length)
      .toBe(loads);
  });
});
