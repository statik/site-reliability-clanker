// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AuditEvent, WorkItem } from "@/api/types";
import { Shell } from "@/components/Shell";
import { testDetail } from "@/pages/workitem/testDetail";

const server = vi.hoisted(() => ({ items: [] as WorkItem[],
  listeners: new Set<(event: unknown) => void>() }));

vi.mock("@/api/client", () => ({
  ApiError: class extends Error {},
  apiGet: () => Promise.resolve(server.items),
  errorMessage: (error: unknown) => String(error),
  signOut: () => Promise.resolve(),
}));

vi.mock("@/state/session", () => ({
  useSession: () => ({
    users: [],
    user: null,
    userName: "alice",
    usersError: null,
    setUser: () => undefined,
    signIn: false,
    asOf: null,
    setAsOf: () => undefined,
  }),
}));
vi.mock("@/state/live", () => ({ useLive: () => ({ connected: true,
  subscribe: (listener: (event: unknown) => void) => {
    server.listeners.add(listener);
    return () => server.listeners.delete(listener);
  } }) }));
vi.mock("@/state/clock", () => ({
  useServerNow: () => new Date("2026-11-17T12:00:00Z"),
  useClockError: () => null,
}));

// The test environment does no layout, so the width of the window is this stand-in for
// matchMedia. `becomeWide` reports the change that a browser sends at the breakpoint.
type WidthListener = (event: { matches: boolean }) => void;
const wideListeners = new Set<WidthListener>();
function becomeWide(): void {
  act(() => {
    for (const listener of wideListeners) {
      listener({ matches: true });
    }
  });
}

let host: HTMLElement;
let root: Root;

function menuButton(): HTMLButtonElement {
  const button = document.querySelector<HTMLButtonElement>("button[aria-controls='app-navigation']");
  if (button === null) {
    throw new Error("the header has no menu button");
  }
  return button;
}

function navigation(): HTMLElement {
  const nav = document.getElementById("app-navigation");
  if (nav === null) {
    throw new Error("the page has no navigation");
  }
  return nav;
}

function content(): HTMLElement {
  const main = document.getElementById("main-content");
  if (main === null) {
    throw new Error("the page has no content region");
  }
  return main;
}

function click(element: Element): void {
  act(() => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
}

function press(key: string): void {
  act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
  });
}

function show(): void {
  act(() => {
    root.render(
      <MemoryRouter initialEntries={["/audit"]}>
        <Shell>
          <p>page</p>
        </Shell>
      </MemoryRouter>,
    );
  });
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("matchMedia", () => ({
    matches: false,
    addEventListener: (_type: string, listener: WidthListener) => wideListeners.add(listener),
    removeEventListener: (_type: string, listener: WidthListener) => wideListeners.delete(listener),
  }));
  server.items = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  wideListeners.clear();
  server.listeners.clear();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("the navigation of a narrow window", () => {
  beforeEach(show);

  it("starts closed, with the page in use", () => {
    expect(menuButton().getAttribute("aria-expanded")).toBe("false");
    expect(menuButton().getAttribute("aria-label")).toBe("Open the navigation");
    expect(content().hasAttribute("inert")).toBe(false);
  });

  it("opens from the menu button, takes the focus and makes the page inert", () => {
    click(menuButton());
    expect(menuButton().getAttribute("aria-expanded")).toBe("true");
    expect(menuButton().getAttribute("aria-label")).toBe("Close the navigation");
    expect(document.activeElement).toBe(navigation());
    expect(content().hasAttribute("inert")).toBe(true);
  });

  it("closes from the menu button and gives the focus back to it", () => {
    click(menuButton());
    click(menuButton());
    expect(menuButton().getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(menuButton());
    expect(content().hasAttribute("inert")).toBe(false);
  });

  it("closes on Escape and gives the focus back to the menu button", () => {
    click(menuButton());
    press("Escape");
    expect(menuButton().getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(menuButton());
  });

  it("stays open on another key", () => {
    click(menuButton());
    press("Enter");
    expect(menuButton().getAttribute("aria-expanded")).toBe("true");
  });

  it("closes when a person picks a page", () => {
    click(menuButton());
    const link = navigation().querySelector("a[href='/timeline']");
    if (link === null) {
      throw new Error("the navigation has no link to the timeline");
    }
    click(link);
    expect(menuButton().getAttribute("aria-expanded")).toBe("false");
    expect(content().hasAttribute("inert")).toBe(false);
  });

  it("closes when the window becomes wide", () => {
    click(menuButton());
    becomeWide();
    expect(menuButton().getAttribute("aria-expanded")).toBe("false");
  });

  it("marks the page of the address as the current one", () => {
    const current = navigation().querySelector("a[aria-current='page']");
    expect(current?.getAttribute("href")).toBe("/audit");
  });
});

function item(id: string, state: string): WorkItem {
  return { ...testDetail().work_item, id, state };
}

function approvalsLink(): HTMLElement {
  const link = navigation().querySelector<HTMLElement>("a[href='/approvals']");
  if (link === null) {
    throw new Error("the navigation has no link to Approvals");
  }
  return link;
}

async function showLoaded(): Promise<void> {
  show();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
}

describe("the count of Approvals in the navigation", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  it("is not there when nothing waits for a decision", async () => {
    server.items = [item("WI-0001", "Applying"), item("WI-0002", "Done")];
    await showLoaded();
    expect(approvalsLink().querySelector(".app-nav-count")).toBeNull();
    expect(approvalsLink().textContent).toBe("Approvals");
  });

  it("says that one work item waits", async () => {
    server.items = [item("WI-0001", "AwaitingApproval"), item("WI-0002", "Failed")];
    await showLoaded();
    expect(approvalsLink().querySelector(".app-nav-count")?.textContent).toBe("1");
    expect(approvalsLink().textContent).toBe("Approvals1: 1 work item waits for a decision");
  });

  it("counts only the work items that wait for a decision", async () => {
    server.items = [item("WI-0001", "AwaitingApproval"), item("WI-0002", "Scheduled"),
      item("WI-0003", "AwaitingApproval"), item("WI-0004", "AwaitingApproval")];
    await showLoaded();
    expect(approvalsLink().querySelector(".app-nav-count")?.textContent).toBe("3");
    expect(approvalsLink().textContent).toContain("3 work items wait for a decision");
  });

  it("counts an incident that needs a human as a decision that waits", async () => {
    server.items = [item("WI-0001", "AwaitingApproval"), item("WI-0002", "NeedsHuman"),
      item("WI-0003", "Failed")];
    await showLoaded();
    expect(approvalsLink().querySelector(".app-nav-count")?.textContent).toBe("2");
  });

  it("follows a change of state without a reload of the page", async () => {
    server.items = [item("WI-0001", "AwaitingApproval")];
    await showLoaded();
    server.items = [item("WI-0001", "Approved")];
    const event = { type: "workitem.state_changed" } as AuditEvent;
    await act(async () => {
      for (const listener of server.listeners) {
        listener(event);
      }
      await vi.advanceTimersByTimeAsync(1000);
    });
    expect(approvalsLink().querySelector(".app-nav-count")).toBeNull();
  });
});
