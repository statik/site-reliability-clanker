// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InstalledPack, Role } from "@/api/types";
import { ApplicationsPanel } from "@/pages/overview/ApplicationsPanel";

const remove = vi.hoisted(() => vi.fn());
const session = vi.hoisted(() => ({ role: "approver" as string, asOf: null as Date | null }));

vi.mock("@/api/client", () => ({
  apiDelete: remove,
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: { name: session.role, display: `The ${session.role}`,
    role: session.role }, asOf: session.asOf }),
}));

function installed(change: Partial<InstalledPack>): InstalledPack {
  return { env: "local", name: "paperboat", position: 1, version: "1.0.0", sha256: "",
    origin: "built in", hostname: false, work_item: "WI-0001", added_at: "",
    title: "Paperboat", url: "http://localhost:8088", release: "1.4.0",
    health: { ts: "", env: "local", app: "paperboat", ok: 995, total: 1000, p95_ms: 41.6,
      version: "1.4.0" },
    routes_by_host: false, ...change };
}

// Out of the order of installation on purpose: the panel sorts by position.
const PACKS = [
  installed({ name: "jupyterhub", position: 2, title: "JupyterHub", url: "", release: "",
    health: null, hostname: true, routes_by_host: true }),
  installed({}),
];

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  session.role = "approver";
  session.asOf = null;
  remove.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function show(packs: InstalledPack[], role: Role = "approver"): void {
  session.role = role;
  act(() => root.render(
    <MemoryRouter><ApplicationsPanel env="local" packs={packs} /></MemoryRouter>));
}

/** The text of the cells of each row of the list, without its head. */
function rows(): string[][] {
  return [...host.querySelectorAll(".cds--structured-list-tbody .cds--structured-list-row")]
    .map((row) => [...row.querySelectorAll(".cds--structured-list-td")]
      .map((cell) => cell.textContent ?? ""));
}

function rowButtons(): HTMLButtonElement[] {
  return [...host.querySelectorAll<HTMLButtonElement>(".cds--structured-list-tbody button")];
}

function modalButton(label: string): HTMLButtonElement {
  const found = [...document.querySelectorAll<HTMLButtonElement>(".cds--modal button")]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`the confirmation has no button ${label}`);
  }
  return found;
}

async function click(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    await Promise.resolve();
  });
}

describe("the applications of an environment", () => {
  it("lists each pack in the order of installation with its address, release and health",
    () => {
      show(PACKS);
      expect(rows()).toEqual([
        ["Paperboatpaperboat", "http://localhost:8088", "1.4.0", "99.5% success, p95 42 ms",
          "Remove"],
        ["JupyterHubjupyterhub", "Not applied yet", "–", "No health sample yet", "Remove"],
      ]);
      const address = host.querySelector<HTMLAnchorElement>("a[href='http://localhost:8088']");
      expect(address?.target).toBe("_blank");
      expect(address?.rel).toBe("noreferrer");
    });

  it("links to the page that adds an application to this environment", () => {
    show(PACKS, "viewer");
    const link = [...host.querySelectorAll("a")]
      .find((candidate) => candidate.textContent === "Add an application");
    expect(link?.getAttribute("href")).toBe("/applications/add?env=local");
  });

  it("offers no removal to a viewer", () => {
    show(PACKS, "viewer");
    expect(rows().map((row) => row.length)).toEqual([4, 4]);
    expect(host.querySelector("button")).toBeNull();
    expect(document.querySelector(".cds--modal")).toBeNull();
    expect(host.textContent).not.toContain("Change");
  });

  it("does not offer to remove the only application, and says why", () => {
    show([installed({})], "admin");
    expect(rowButtons().map((button) => button.disabled)).toEqual([true]);
    expect(host.textContent).toContain(
      "An environment keeps at least one application, so this one cannot be removed.");
  });

  it("does not remove an application while it shows a past time", () => {
    session.asOf = new Date("2026-11-30T00:00:00Z");
    show(PACKS, "admin");
    expect(rowButtons().map((button) => button.disabled)).toEqual([true, true]);
    expect(host.textContent).toContain("You are viewing a past time.");
  });
});

describe("the removal of an application", () => {
  it("asks first, then sends the removal and links to its work item", async () => {
    remove.mockResolvedValue({ id: "WI-0012", title: "Remove JupyterHub and its database" });
    show(PACKS);
    const jupyterhub = rowButtons()[1];
    if (jupyterhub === undefined) {
      throw new Error("the row of JupyterHub has no button");
    }
    await click(jupyterhub);
    expect(remove).not.toHaveBeenCalled();
    const modal = document.querySelector(".cds--modal.is-visible");
    expect(modal?.textContent).toContain("Remove JupyterHub from local?");
    expect(modal?.textContent).toContain("Tier T3");
    expect(modal?.textContent).toContain("the apply removes JupyterHub, its database and " +
      "the data of the application");
    await click(modalButton("Remove JupyterHub"));
    expect(remove).toHaveBeenCalledExactlyOnceWith("/environments/local/packs/jupyterhub");
    const link = host.querySelector("a[href='/work/WI-0012']");
    expect(link?.textContent).toBe("WI-0012 · Remove JupyterHub and its database");
    expect(host.textContent).toContain("It plans, then waits for the approvals of tier T3.");
    expect(document.querySelector(".cds--modal.is-visible")).toBeNull();
  });

  it("sends nothing when the person cancels", async () => {
    show(PACKS);
    const first = rowButtons()[0];
    if (first === undefined) {
      throw new Error("the row of Paperboat has no button");
    }
    await click(first);
    await click(modalButton("Cancel"));
    expect(remove).not.toHaveBeenCalled();
    expect(document.querySelector(".cds--modal.is-visible")).toBeNull();
  });

  it("shows the reason when the server refuses", async () => {
    remove.mockRejectedValue(new Error("WI-0011 is open (state Applying)"));
    show(PACKS, "admin");
    const first = rowButtons()[0];
    if (first === undefined) {
      throw new Error("the row of Paperboat has no button");
    }
    await click(first);
    await click(modalButton("Remove Paperboat"));
    expect(host.textContent).toContain("The removal did not start.");
    expect(host.textContent).toContain("WI-0011 is open (state Applying)");
    expect(host.querySelector("a[href^='/work/']")).toBeNull();
  });
});
