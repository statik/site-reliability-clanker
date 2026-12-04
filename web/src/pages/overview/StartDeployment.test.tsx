// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { EnvironmentSummary, Role } from "@/api/types";
import { StartDeployment } from "@/pages/OverviewPage";

const post = vi.hoisted(() => vi.fn());
const session = vi.hoisted(() => ({ role: "admin" as Role }));

vi.mock("@/api/client", () => ({
  apiPost: post,
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: { name: session.role, role: session.role }, asOf: null }),
}));

function environment(change: Partial<EnvironmentSummary> = {}): EnvironmentSummary {
  return { name: "aws-dev", cloud: "aws", layers: {}, versions: {}, health: null, app_url: "",
    open_work_items: 0, deployed: false, snapshot_ts: "", start_blocker: "", no_runner: "",
    packs: [],
    ...change };
}

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  session.role = "admin";
  post.mockReset();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function show(env: EnvironmentSummary): HTMLButtonElement | undefined {
  act(() => root.render(
    <MemoryRouter initialEntries={["/"]}>
      <Routes>
        <Route path="/" element={<StartDeployment env={env} />} />
        <Route path="/work/:id" element={<p>Page of the new work item</p>} />
      </Routes>
    </MemoryRouter>));
  return [...host.querySelectorAll("button")]
    .find((candidate) => candidate.textContent?.trim() === "Start a deployment");
}

it("starts a deployment of an environment with none and opens its work item", async () => {
  post.mockResolvedValue({ id: "WI-0001" });
  const button = show(environment());
  expect(button?.disabled).toBe(false);
  await act(async () => {
    button?.click();
  });
  expect(post).toHaveBeenCalledWith("/environments/aws-dev/blank-slate", {});
  expect(host.textContent).toContain("Page of the new work item");
});

it("offers nothing when the server says why a deployment cannot start", () => {
  expect(show(environment({ open_work_items: 1,
    start_blocker: "WI-0002 is open (state Detected)" }))).toBeUndefined();
  expect(show(environment({ deployed: true,
    start_blocker: "layer 50-app of aws-dev is applied" }))).toBeUndefined();
});

it("offers a deployment while only work that does not block it is open", () => {
  expect(show(environment({ open_work_items: 1 }))?.disabled).toBe(false);
});

it("is off for a role that may not start a deployment, and says why", () => {
  session.role = "approver";
  expect(show(environment())?.disabled).toBe(true);
  expect(host.textContent).toContain("Only an admin can start a deployment.");
});

it("shows the refusal of the server", async () => {
  post.mockRejectedValue(new Error("WI-0003 is open (state Detected)"));
  const button = show(environment());
  await act(async () => {
    button?.click();
  });
  expect(host.textContent).toContain("WI-0003 is open (state Detected)");
});
