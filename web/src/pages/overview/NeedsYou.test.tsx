// @vitest-environment happy-dom
import { act } from "react";
import type { ReactNode } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { CatchUp, EnvironmentSummary, Role, WorkItem } from "@/api/types";
import { CatchUpPanel, EnvironmentTile, NeedsYou, WaitingNotice } from "@/pages/OverviewPage";
import { testDetail } from "@/pages/workitem/testDetail";

const session = vi.hoisted(() => ({ role: "approver" as Role }));

vi.mock("@/api/client", () => ({
  apiPost: vi.fn(),
  errorMessage: (error: unknown) => String(error),
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: { name: session.role, role: session.role }, asOf: null }),
}));

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  session.role = "approver";
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function show(node: ReactNode): void {
  act(() => root.render(
    <MemoryRouter initialEntries={["/"]}>
      <Routes>
        <Route path="/" element={node} />
        <Route path="/work/:id" element={<p>Page of the work item</p>} />
        <Route path="/approvals" element={<p>Page of Approvals</p>} />
      </Routes>
    </MemoryRouter>));
}

function waiting(...ids: string[]): WorkItem[] {
  return ids.map((id) => ({ ...testDetail().work_item, id, state: "AwaitingApproval",
    title: `Change ${id}` }));
}

function links(): { text: string; href: string | null }[] {
  return [...host.querySelectorAll("a")].map((link) => ({ text: link.textContent?.trim() ?? "",
    href: link.getAttribute("href") }));
}

function click(text: string): void {
  const link = [...host.querySelectorAll("a")].find((found) => found.textContent?.trim() === text);
  if (link === undefined) {
    throw new Error(`the page has no link ${text}`);
  }
  act(() => {
    link.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
  });
}

describe("the notice at the top of the Overview", () => {
  it("is not there when nothing waits for a decision", () => {
    show(<WaitingNotice waiting={[]} />);
    expect(host.textContent).toBe("");
  });

  it("names the one work item that waits and opens it", () => {
    show(<WaitingNotice waiting={waiting("WI-0007")} />);
    expect(host.textContent).toContain("1 work item waits for a decision.");
    expect(host.textContent).toContain("WI-0007: Change WI-0007.");
    expect(links()).toEqual([{ text: "Review and decide", href: "/work/WI-0007" }]);
    click("Review and decide");
    expect(host.textContent).toBe("Page of the work item");
  });

  it("names the count of many work items and opens Approvals", () => {
    show(<WaitingNotice waiting={waiting("WI-0007", "WI-0008", "WI-0009")} />);
    expect(host.textContent).toContain("3 work items wait for a decision.");
    expect(host.textContent).toContain("WI-0007, WI-0008, WI-0009.");
    expect(links()).toEqual([{ text: "Open Approvals", href: "/approvals" }]);
    click("Open Approvals");
    expect(host.textContent).toBe("Page of Approvals");
  });

  it("does not ask a viewer to decide", () => {
    session.role = "viewer";
    show(<WaitingNotice waiting={waiting("WI-0007")} />);
    expect(links()).toEqual([{ text: "Review", href: "/work/WI-0007" }]);
  });
});

describe("Needs you", () => {
  it("says that nothing waits when no work item waits", () => {
    show(<NeedsYou waiting={[]} />);
    expect(host.textContent).toBe("Nothing waits for a decision.");
  });

  it("says that each work item waits for the person and offers to review and decide", () => {
    show(<NeedsYou waiting={waiting("WI-0007", "WI-0008")} />);
    expect(host.textContent?.match(/Waits for your decision/g)).toHaveLength(2);
    expect(links()).toEqual([{ text: "Review and decide", href: "/work/WI-0007" },
      { text: "Review and decide", href: "/work/WI-0008" }]);
  });

  it("lists an incident that needs a human with its kind and opens it", () => {
    const incident: WorkItem = { ...testDetail().work_item, id: "WI-0009", kind: "incident",
      state: "NeedsHuman", tier: "", title: "Incident: errors", layers: [] };
    show(<NeedsYou waiting={[incident, ...waiting("WI-0007")]} />);
    expect(host.textContent).toContain("WI-0009 · Incident: errors");
    expect(host.textContent).toContain("This incident needs your decision");
    expect(host.textContent).not.toContain("No tier yet");
    expect(links()[0]).toEqual({ text: "Review and decide", href: "/work/WI-0009" });
    session.role = "viewer";
    show(<NeedsYou waiting={[incident]} />);
    expect(host.textContent).toContain("This incident waits for an approver");
  });

  it("does not tell the person who asked for a run that it waits for that person", () => {
    const run: WorkItem = { ...testDetail().work_item, id: "WI-0011",
      kind: "runbook:restart-component", state: "AwaitingApproval", tier: "T1",
      title: "Runbook: restart-component", layers: [] };
    show(<NeedsYou waiting={[run]} />);
    expect(host.textContent).toContain("This run waits for a decision");
    expect(host.textContent).not.toContain("your decision");
  });

  it("does not ask a viewer to decide", () => {
    session.role = "viewer";
    show(<NeedsYou waiting={waiting("WI-0007")} />);
    expect(host.textContent).toContain("Waits for an approver");
    expect(host.textContent).not.toContain("your decision");
    expect(links()).toEqual([{ text: "Review", href: "/work/WI-0007" }]);
  });
});

const CATCH_UP: CatchUp = { since: "2026-11-20T00:00:00.000Z", applied: 1, failed: 0,
  rolled_back: 0, incidents: 0, waiting: 4, narrative: "Since 2026-11-20: 1 change applied.",
  narrative_source: "counts from the audit log" };

describe("the catch-up", () => {
  it("shows the live count of decisions that wait and links it to Approvals", () => {
    show(<CatchUpPanel catchUp={CATCH_UP} waiting={1} />);
    const decisions = links().find((link) => link.text === "Decisions waiting");
    expect(decisions?.href).toBe("/approvals");
    expect(host.querySelector(".app-big")?.textContent).toBe("1");
  });
});

function environment(open: number): EnvironmentSummary {
  return { name: "test-env", cloud: "aws", layers: {}, versions: {}, health: null, app_url: "",
    open_work_items: open, deployed: true, snapshot_ts: "", start_blocker: "deployed",
    no_runner: "",
    packs: [] };
}

describe("the tile of an environment", () => {
  it("counts the open work items in the singular and the plural", () => {
    for (const [open, text] of [[0, "0 open work items"], [1, "1 open work item"],
      [2, "2 open work items"]] as const) {
      show(<EnvironmentTile env={environment(open)} />);
      expect(links().find((link) => link.href === "/activity")?.text).toBe(text);
    }
  });
});
