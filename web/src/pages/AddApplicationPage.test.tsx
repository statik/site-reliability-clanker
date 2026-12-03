// @vitest-environment happy-dom
import { act } from "react";
import type { ReactNode } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { CatalogPack, PackCatalog, Role, User } from "@/api/types";
import type { ApiState } from "@/hooks/useApi";
import { AddApplicationPage, CatalogList, INPUT_NOTE, LICENCE_NOTE }
  from "@/pages/AddApplicationPage";

const post = vi.hoisted(() => vi.fn());
const api = vi.hoisted(() => ({ state: null as unknown, paths: [] as (string | null)[] }));
const session = vi.hoisted(() => ({ user: null as unknown }));

vi.mock("@/api/client", () => ({
  apiPost: post,
  apiDelete: vi.fn(),
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/hooks/useApi", () => ({
  useApi: (path: string | null) => {
    api.paths.push(path);
    return api.state;
  },
  workItemEvent: () => true,
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: session.user, asOf: null }),
}));

function person(role: Role): User {
  return { name: role, display: `The ${role}`, role, email: `${role}@example.com`,
    last_seen: "", self_declared: false };
}

function pack(change: Partial<CatalogPack>): CatalogPack {
  return { name: "jupyterhub", title: "JupyterHub", description: "Notebooks for a team.",
    version: "0.3.0", first_release: "4.2.0", origin: "built in",
    needs: ["its own namespace, database and shared volume", "the host name jupyterhub",
      "the namespace jupyterhub-workloads for the pods that it starts"],
    installed: false, licence_inputs: [], ...change };
}

const CATALOG: PackCatalog = { env: "local", packs: [
  pack({ name: "connect", title: "Connect", description: "Publishes reports.",
    needs: ["its own namespace, database and shared volume",
      "a value that a person gives: Licence key (the setting CLANKER_PACK_CONNECT_LICENSE_KEY)"],
    blocked: "the pack connect needs the setting CLANKER_PACK_CONNECT_LICENSE_KEY" }),
  pack({}),
  pack({ name: "paperboat", title: "Paperboat", description: "The sample application.",
    installed: true }),
] };

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  post.mockReset();
  api.paths = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function routed(node: ReactNode, path = "/applications/add"): ReactNode {
  return (
    // A new key starts a new router, so that each address of a test takes effect.
    <MemoryRouter key={path} initialEntries={[path]}>
      <Routes>
        <Route path="/applications/add" element={node} />
      </Routes>
    </MemoryRouter>
  );
}

function show(role: Role, catalog: PackCatalog = CATALOG): void {
  act(() => root.render(routed(
    <CatalogList catalog={catalog} user={person(role)} pastTime={false} />)));
}

/** The tile of a pack, found by its title. */
function tile(title: string): HTMLElement {
  const found = [...host.querySelectorAll<HTMLElement>(".cds--tile")]
    .find((candidate) => candidate.querySelector("h3")?.textContent === title);
  if (found === undefined) {
    throw new Error(`the page has no tile ${title}`);
  }
  return found;
}

function addButton(title: string): HTMLButtonElement | null {
  return [...tile(title).querySelectorAll("button")]
    .find((candidate) => candidate.textContent?.trim() === "Add") ?? null;
}

async function click(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    await Promise.resolve();
  });
}

describe("the catalog of an environment", () => {
  it("shows what a pack needs, its version and its first release", () => {
    show("approver");
    const jupyterhub = tile("JupyterHub");
    expect([...jupyterhub.querySelectorAll("li")].map((item) => item.textContent)).toEqual(
      CATALOG.packs[1]?.needs);
    expect(jupyterhub.textContent).toContain("Notebooks for a team.");
    expect(jupyterhub.textContent).toContain("Pack version 0.3.0 · first release 4.2.0");
    expect(jupyterhub.textContent).not.toContain(INPUT_NOTE);
    expect(addButton("JupyterHub")?.disabled).toBe(false);
  });

  it("says where a value that a person gives goes, and why a pack cannot be added", () => {
    show("admin");
    const connect = tile("Connect");
    expect(connect.textContent).toContain(INPUT_NOTE);
    expect(INPUT_NOTE).toContain("secrets.env");
    expect(INPUT_NOTE).toContain("Parameter Store as a SecureString");
    expect(connect.textContent).toContain("It cannot be added now.");
    expect(connect.textContent).toContain(
      "the pack connect needs the setting CLANKER_PACK_CONNECT_LICENSE_KEY");
    expect(addButton("Connect")?.disabled).toBe(true);
  });

  it("lists an installed pack last, as installed and with no button", () => {
    show("admin");
    const titles = [...host.querySelectorAll(".cds--tile h3")].map((title) => title.textContent);
    expect(titles).toEqual(["Connect", "JupyterHub", "Paperboat"]);
    expect(tile("Paperboat").textContent).toContain("Installed");
    expect(addButton("Paperboat")).toBeNull();
  });

  it("says when every pack is installed", () => {
    show("admin", { env: "local", packs: [pack({ installed: true })] });
    expect(host.textContent).toContain("Every application of the catalog is installed in local.");
  });

  it("does not let a viewer add, and says why", async () => {
    show("viewer");
    expect(addButton("JupyterHub")?.disabled).toBe(true);
    expect(host.textContent).toContain(
      "Only an approver or an admin adds an application. You are The viewer (viewer).");
    const button = addButton("JupyterHub");
    if (button !== null) {
      await click(button);
    }
    expect(post).not.toHaveBeenCalled();
  });
});

describe("the button Add", () => {
  it("sends the addition and links to its work item", async () => {
    post.mockResolvedValue({ id: "WI-0014", title: "Add JupyterHub" });
    show("approver");
    const button = addButton("JupyterHub");
    if (button === null) {
      throw new Error("the tile of JupyterHub has no button Add");
    }
    await click(button);
    expect(post).toHaveBeenCalledExactlyOnceWith("/environments/local/packs",
      { name: "jupyterhub" });
    expect(host.textContent).toContain("The addition started.");
    expect(host.querySelector("a[href='/work/WI-0014']")?.textContent)
      .toBe("WI-0014 · Add JupyterHub");
  });

  it("shows the reason when the server refuses", async () => {
    post.mockRejectedValue(
      new Error("this environment has no domain for the host names of applications"));
    show("admin");
    const button = addButton("JupyterHub");
    if (button === null) {
      throw new Error("the tile of JupyterHub has no button Add");
    }
    await click(button);
    expect(host.textContent).toContain("The addition did not start.");
    expect(host.textContent)
      .toContain("this environment has no domain for the host names of applications");
  });
});

const CONNECT_VM = pack({ name: "connect-vm", title: "Posit Connect VM",
  description: "It needs a licence file or key, now or later. To evaluate it, request " +
    "Posit's free 30-day trial licence: https://posit.co/trial-license/",
  needs: ["a machine of its own on AWS (r7g.large) with a data volume of 100 GiB, and its " +
    "own database", "a value that a person gives: Licence key or Licence file, with the " +
    "pack or later with \"Give a licence\" on the Overview (Give it later)"],
  licence_inputs: [{ key: "license-key", title: "Licence key", kind: "text" },
    { key: "license-file", title: "Licence file", kind: "file" }] });

describe("the licence of a host pack", () => {
  it("links the trial licence and offers the licence now or later", () => {
    show("approver", { env: "aws-sandbox", packs: [CONNECT_VM] });
    const vm = tile("Posit Connect VM");
    expect(vm.querySelector<HTMLAnchorElement>("a[href='https://posit.co/trial-license/']")
      ?.target).toBe("_blank");
    expect(vm.textContent).toContain(LICENCE_NOTE);
    expect(vm.textContent).not.toContain(INPUT_NOTE);
    expect(vm.querySelector("#connect-vm-add-licence-key")).not.toBeNull();
    expect(vm.querySelector("input[type='file']")).not.toBeNull();
  });

  it("sends the key with the addition, and no inputs without one", async () => {
    post.mockResolvedValue({ id: "WI-0015", title: "Add Posit Connect VM" });
    show("approver", { env: "aws-sandbox", packs: [CONNECT_VM] });
    const button = addButton("Posit Connect VM");
    if (button === null) {
      throw new Error("the tile has no button Add");
    }
    await click(button);
    await act(async () => {
      await Promise.resolve();
    });
    expect(post).toHaveBeenLastCalledWith("/environments/aws-sandbox/packs",
      { name: "connect-vm" });
    const key = tile("Posit Connect VM").querySelector<HTMLInputElement>(
      "#connect-vm-add-licence-key");
    if (key === null) {
      throw new Error("the tile has no field for the key");
    }
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set
        ?.call(key, "TEST-KEY-0042");
      key.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click(button);
    await act(async () => {
      await Promise.resolve();
    });
    expect(post).toHaveBeenLastCalledWith("/environments/aws-sandbox/packs",
      { name: "connect-vm", inputs: { "license-key": "TEST-KEY-0042" } });
  });
});

function page(path: string, state: Partial<ApiState<PackCatalog>>): void {
  api.state = { data: null, error: null, status: null, loading: false,
    reload: () => undefined, ...state };
  session.user = person("admin");
  act(() => root.render(routed(<AddApplicationPage />, path)));
}

describe("the page Add an application", () => {
  it("loads the catalog of the environment of the address, or of the first", () => {
    page("/applications/add?env=staging", { loading: true });
    expect(api.paths.at(-1)).toBe("/packs?env=staging");
    expect(host.textContent).toContain("Loading the catalog");
    page("/applications/add", { data: CATALOG });
    expect(api.paths.at(-1)).toBe("/packs");
    expect(host.textContent).toContain("JupyterHub");
  });

  it("shows the error of the server", () => {
    page("/applications/add", { error: "environment \"nope\" does not exist" });
    expect(host.textContent).toContain("Could not load the catalog.");
    expect(host.textContent).toContain("environment \"nope\" does not exist");
  });
});
