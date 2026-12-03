// @vitest-environment happy-dom
import { act } from "react";
import type { ReactNode } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AuditEvent, IncidentOffer, Role, RunbookDefinition, WorkItemDetail }
  from "@/api/types";
import { IncidentSteps } from "@/pages/workitem/IncidentActions";
import { NextStep } from "@/pages/workitem/NextStep";
import { testDetail } from "@/pages/workitem/testDetail";

const client = vi.hoisted(() => ({ post: vi.fn() }));
const session = vi.hoisted(() => ({ role: "admin" as Role }));

vi.mock("@/api/client", () => ({
  apiPost: client.post,
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: { name: session.role, role: session.role }, asOf: null }),
}));

const RESTART: RunbookDefinition = { name: "restart-component", pack: "paperboat",
  title: "Restart a component",
  description: "Restart one component.", tier: "T1", incident_mitigation: true,
  inputs: { component: { type: "string", description: "The component.",
    values: ["api", "worker"] } } };

function incident(state = "NeedsHuman", offer: Partial<IncidentOffer> = {}): WorkItemDetail {
  return testDetail({ kind: "incident", state, layers: [], title: "Incident: errors" }, {
    outcome: { state, from: "Drafting", by: "investigator",
      reason: "no routine runbook mitigates it", at: "2026-11-21T02:05:00.000Z" },
    incident: { possible: state === "NeedsHuman", roles: ["approver", "admin"],
      runbooks: [RESTART], ...offer } });
}

let host: HTMLElement;
let root: Root;
let changed: number;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  session.role = "admin";
  changed = 0;
  client.post.mockReset();
  client.post.mockResolvedValue({});
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function show(node: ReactNode): void {
  act(() => root.render(<MemoryRouter>{node}</MemoryRouter>));
}

function showStep(detail: WorkItemDetail): void {
  show(<NextStep detail={detail} onChanged={() => { changed += 1; }} />);
}

function button(label: string): HTMLButtonElement {
  const found = [...host.querySelectorAll("button")]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`the page has no button ${label}`);
  }
  return found;
}

function labels(): string[] {
  return [...host.querySelectorAll("button")].map((found) => found.textContent?.trim() ?? "");
}

/** Sets the value of a field as a person does, so that React sees the change. */
function enter(id: string, value: string): void {
  const field = host.querySelector(`#${id}`);
  if (!(field instanceof HTMLTextAreaElement || field instanceof HTMLSelectElement)) {
    throw new Error(`the page has no field ${id}`);
  }
  const prototype = Object.getPrototypeOf(field) as object;
  act(() => {
    Object.getOwnPropertyDescriptor(prototype, "value")?.set?.call(field, value);
    field.dispatchEvent(new Event(field instanceof HTMLSelectElement ? "change" : "input",
      { bubbles: true }));
  });
}

async function click(label: string): Promise<void> {
  await act(async () => {
    button(label).click();
    await Promise.resolve();
  });
}

const ACTIONS = ["Resolve", "Run the runbook", "Open a debug session", "Propose a change"];

describe("the actions of an incident that needs a human", () => {
  it("offers the four actions under the next step", () => {
    showStep(incident());
    expect(host.textContent).toContain("This incident needs a human decision.");
    expect(labels()).toEqual(ACTIONS);
    expect(button("Resolve").disabled).toBe(true);
    expect(ACTIONS.slice(1).filter((label) => button(label).disabled)).toEqual([]);
  });

  it("resolves the incident only with a note", async () => {
    showStep(incident());
    enter("WI-0001-resolve-note", "   ");
    expect(button("Resolve").disabled).toBe(true);
    enter("WI-0001-resolve-note", "transient during a deployment");
    await click("Resolve");
    expect(client.post).toHaveBeenCalledExactlyOnceWith("/work-items/WI-0001/resolve",
      { note: "transient during a deployment" });
    expect(changed).toBe(1);
    expect(host.textContent).toContain("The incident is resolved.");
  });

  it("runs a routine runbook with the values that the person chose", async () => {
    showStep(incident());
    enter("WI-0001-runbook-component", "worker");
    await click("Run the runbook");
    expect(client.post).toHaveBeenCalledExactlyOnceWith("/work-items/WI-0001/runbook",
      { runbook: "restart-component", params: { component: "worker" } });
  });

  it("opens a debug session and hands the incident to the Author with the note", async () => {
    showStep(incident());
    await click("Open a debug session");
    enter("WI-0001-change-note", "run two replicas of the api");
    await click("Propose a change");
    expect(client.post.mock.calls).toEqual([["/work-items/WI-0001/debug-session", {}],
      ["/work-items/WI-0001/propose-change", { note: "run two replicas of the api" }]]);
    expect(changed).toBe(2);
  });

  it("shows why the server refused", async () => {
    client.post.mockRejectedValue(new Error("runbook restart-component has no standing " +
      "approval"));
    showStep(incident());
    await click("Run the runbook");
    expect(host.textContent).toContain("The server refused.");
    expect(host.textContent).toContain("has no standing approval");
    expect(changed).toBe(0);
  });

  it("points to the Runbooks page when no routine runbook can run", () => {
    showStep(incident("NeedsHuman", { runbooks: [] }));
    expect(host.textContent).toContain("No routine runbook can run now");
    expect(host.querySelector("a[href='/runbooks']")).not.toBeNull();
    expect(labels()).toEqual(["Resolve", "Open a debug session", "Propose a change"]);
  });

  it("runs the first runbook when the list was empty at first", async () => {
    showStep(incident("NeedsHuman", { runbooks: [] }));
    showStep(incident());
    await click("Run the runbook");
    expect(client.post).toHaveBeenCalledExactlyOnceWith("/work-items/WI-0001/runbook",
      { runbook: "restart-component", params: { component: "api" } });
  });

  it("turns every action off for a viewer and says why", () => {
    session.role = "viewer";
    showStep(incident());
    expect(host.textContent).toContain("You have the role viewer. This needs the role " +
      "approver or admin.");
    expect(ACTIONS.filter((label) => !button(label).disabled)).toEqual([]);
  });

  it("is gone after the incident is resolved", () => {
    showStep(incident("Done"));
    expect(labels()).toEqual([]);
    expect(host.textContent).toContain("Done.");
  });
});

function event(seq: number, type: string, summary: string,
  data: Record<string, unknown> = {}): AuditEvent {
  return { seq, ts: "2026-11-21T02:10:00.000Z", wall_ts: "", type, actor: "alice", summary,
    data, prev_hash: "", hash: "" };
}

describe("the steps taken for an incident", () => {
  it("lists each step with a link to its work item, and nothing else", () => {
    show(<IncidentSteps events={[
      event(0, "incident.diagnosed", "Diagnosis: the api is stuck"),
      event(1, "incident.escalated", "Incident needs a human: not confirmed"),
      event(2, "incident.runbook_started", "Runbook restart-component started as WI-0002",
        { run: "WI-0002" }),
      event(3, "incident.debug_session_opened", "Alice Ng opened debug session WI-0003",
        { session: "WI-0003" }),
      event(4, "incident.change_requested", "Alice Ng asked the Author to propose a change"),
      event(5, "agent.failed", "The Author proposed no change: no recording"),
    ]} />);
    expect(host.querySelectorAll("li")).toHaveLength(5);
    expect(host.textContent).toContain("Incident needs a human: not confirmed");
    expect(host.textContent).not.toContain("the api is stuck");
    expect([...host.querySelectorAll("a")].map((link) => link.getAttribute("href")))
      .toEqual(["/work/WI-0002", "/work/WI-0003"]);
  });

  it("shows nothing when no step was taken", () => {
    show(<IncidentSteps events={[]} />);
    expect(host.textContent).toBe("");
  });
});
