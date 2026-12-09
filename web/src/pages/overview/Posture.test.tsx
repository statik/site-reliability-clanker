// @vitest-environment happy-dom
import { act } from "react";
import type { ReactNode } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { EnvironmentSummary, InstalledPack, Posture } from "@/api/types";
import { componentLabel, EnvironmentTile, PostureMatrix } from "@/pages/OverviewPage";

vi.mock("@/state/session", () => ({
  useSession: () => ({ user: { name: "carol", role: "viewer" }, asOf: null }),
}));

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function show(node: ReactNode): void {
  act(() => root.render(<MemoryRouter>{node}</MemoryRouter>));
}

const CURRENT = { current: "1.0.0", latest: "1.0.0", behind: 0, status: "current" };

it("names each pack of the posture by its title and each platform part by its label", () => {
  const posture: Posture = {
    components: ["kubernetes", "node_image", "postgres", "paperboat", "jupyterhub", "custom"],
    labels: { paperboat: "Paperboat", jupyterhub: "JupyterHub" },
    rows: [{ env: "local", cells: { jupyterhub: CURRENT } }],
    as_of: "",
  };
  show(<PostureMatrix posture={posture} />);
  const heads = [...host.querySelectorAll(".cds--structured-list-th")]
    .map((cell) => cell.textContent);
  expect(heads).toEqual(["Environment", "Kubernetes", "Node image", "Postgres", "Paperboat",
    "JupyterHub", "custom"]);
});

function installed(name: string, title: string): InstalledPack {
  return { env: "local", name, position: 1, version: "1.0.0", sha256: "", origin: "built in",
    hostname: false, work_item: "", added_at: "", title, url: "", release: "", health: null,
    routes_by_host: false, credentials: [], description: "", licence: null };
}

it("names each application of the tile of an environment by the title of its pack", () => {
  const env: EnvironmentSummary = { name: "local", cloud: "local", layers: {},
    versions: { kubernetes: "1.33", jupyterhub: "4.2.0", orphan: "2.0" }, health: null,
    app_url: "", open_work_items: 0, deployed: true, snapshot_ts: "", start_blocker: "x",
    no_runner: "", packs: [installed("jupyterhub", "JupyterHub")] };
  show(<EnvironmentTile env={env} />);
  const tags = [...host.querySelectorAll(".cds--tag")].map((tag) => tag.textContent);
  expect(tags).toEqual(expect.arrayContaining(["Kubernetes 1.33", "JupyterHub 4.2.0",
    "orphan 2.0"]));
});

it("shows an environment without a runner, its reason and no deployment to start", () => {
  const reason = "Google Cloud has no runner yet: slice 6 of #388";
  const env: EnvironmentSummary = { name: "gcp-dev", cloud: "gcp", layers: {}, versions: {},
    health: null, app_url: "", open_work_items: 0, deployed: false, snapshot_ts: "",
    start_blocker: reason, no_runner: reason, packs: [] };
  show(<EnvironmentTile env={env} />);
  const tags = [...host.querySelectorAll(".cds--tag")].map((tag) => tag.textContent);
  expect(tags).toContain("No runner");
  expect(tags).not.toContain("Not deployed");
  expect(host.textContent).toContain(reason + ". The dashboard, the API, the forge and the " +
    "sign-in work");
  expect(host.textContent).not.toContain("Start a deployment");
});

it("prefers the label of a platform part to the title of a pack with the same name", () => {
  expect(componentLabel("postgres", { postgres: "A pack" })).toBe("Postgres");
  expect(componentLabel("paperboat", {})).toBe("paperboat");
});
