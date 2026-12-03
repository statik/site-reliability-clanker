// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InstalledPack, PackLicence, PackLicenceInput, Role } from "@/api/types";
import { ApplicationsPanel } from "@/pages/overview/ApplicationsPanel";
import { licenceValues, MAX_LICENCE_FILE, NO_LICENCE } from "@/pages/overview/PackLicence";

const post = vi.hoisted(() => vi.fn());
const session = vi.hoisted(() => ({ role: "approver" as string, asOf: null as Date | null }));

vi.mock("@/api/client", () => ({
  apiDelete: vi.fn(),
  apiPost: post,
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: { name: session.role, display: `The ${session.role}`,
    role: session.role }, asOf: session.asOf }),
}));

const INPUTS: PackLicenceInput[] = [
  { key: "license-key", title: "Licence key", kind: "text" },
  { key: "license-file", title: "Licence file", kind: "file" },
];

function licence(change: Partial<PackLicence>): PackLicence {
  return { needed: true, given: [], status: ["Trial-Type: Verified", "Status: Expired"],
    status_at: "2026-12-03T10:00:00Z", inputs: INPUTS, ...change };
}

function connectVM(change: Partial<InstalledPack>): InstalledPack {
  return { env: "aws-sandbox", name: "connect-vm", position: 2, version: "0.1.0", sha256: "",
    origin: "built in", hostname: false, work_item: "WI-0001", added_at: "",
    title: "Posit Connect VM", url: "", release: "2026.11.1", health: null,
    routes_by_host: true, credentials: [{ key: "admin-password", title: "Admin password" }],
    description: "Posit Connect on a machine of its own on AWS. To evaluate it, request " +
      "Posit's free 30-day trial licence: https://posit.co/trial-license/",
    licence: licence({}), ...change };
}

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  post.mockReset();
  session.asOf = null;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function show(packs: InstalledPack[], role: Role): void {
  session.role = role;
  act(() => root.render(
    <MemoryRouter><ApplicationsPanel env="aws-sandbox" packs={packs} /></MemoryRouter>));
}

function buttonNamed(label: string): HTMLButtonElement {
  const found = [...document.querySelectorAll<HTMLButtonElement>("button")]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`no button ${label}`);
  }
  return found;
}

async function click(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    await Promise.resolve();
  });
}

async function settle(): Promise<void> {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function type(input: HTMLInputElement, value: string): void {
  act(() => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
    setter?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("a host pack that needs a licence", () => {
  it("shows Needs a licence instead of its health, the status, and the trial link", () => {
    show([connectVM({})], "viewer");
    const row = host.querySelector(".cds--structured-list-tbody .cds--structured-list-row");
    expect(row?.textContent).toContain("Needs a licence");
    expect(row?.textContent).not.toContain("No health sample yet");
    expect(host.textContent).toContain("Posit Connect VM needs a licence");
    expect(host.querySelector("pre")?.textContent).toBe(
      "Trial-Type: Verified\nStatus: Expired");
    const trial = host.querySelector<HTMLAnchorElement>(
      "a[href='https://posit.co/trial-license/']");
    expect(trial?.target).toBe("_blank");
    expect(host.textContent).not.toContain("Give a licence");
  });

  it("hides the sign-in, which waits for the licence", () => {
    show([connectVM({})], "admin");
    expect(host.textContent).not.toContain("Show the sign-in of Posit Connect VM");
    show([connectVM({ licence: licence({ needed: false, given: ["license-file"] }) })],
      "admin");
    expect(host.textContent).toContain("Show the sign-in of Posit Connect VM");
    expect(host.textContent).not.toContain("needs a licence");
  });

  it("keeps a new licence possible once one is on the machine, for the end of a trial",
    () => {
      show([connectVM({ licence: licence({ needed: false, given: ["license-file"],
        given_by: "alice", given_at: "2026-12-03T11:00:00Z" }) })], "approver");
      expect(host.textContent).toContain("The licence of Posit Connect VM");
      expect(host.textContent).toContain(
        "alice gave license-file at 2026-12-03T11:00:00Z. It is on the machine.");
      expect(buttonNamed("Give a new licence")).toBeDefined();
      const row = host.querySelector(".cds--structured-list-tbody .cds--structured-list-row");
      expect(row?.textContent).not.toContain("Needs a licence");
    });

  it("lets an approver give a licence key, and links the work item that brings it",
    async () => {
      post.mockResolvedValue({ pack: "connect-vm", given: ["license-key"],
        work_item: { id: "WI-0042", title: "Apply the new inputs of Posit Connect VM" },
        note: "The inputs are saved. WI-0042 brings them to the host after its approval." });
      show([connectVM({})], "approver");
      await click(buttonNamed("Give a licence"));
      const key = document.querySelector<HTMLInputElement>("#connect-vm-licence-key");
      if (key === null) {
        throw new Error("the form has no field for the key");
      }
      type(key, "TEST-KEY-0042");
      await click(buttonNamed("Give the licence"));
      await settle();
      expect(post).toHaveBeenCalledExactlyOnceWith(
        "/environments/aws-sandbox/packs/connect-vm/inputs",
        { values: { "license-key": "TEST-KEY-0042" } });
      expect(document.body.textContent).toContain("The licence is saved.");
      expect(document.querySelector("a[href='/work/WI-0042']")?.textContent)
        .toContain("WI-0042");
    });

  it("asks for a file or a key before it sends anything", async () => {
    show([connectVM({})], "admin");
    await click(buttonNamed("Give a licence"));
    await click(buttonNamed("Give the licence"));
    await settle();
    expect(post).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain(
      "Choose the licence file or enter the licence key.");
  });

  it("offers no licence in a past time", () => {
    session.asOf = new Date("2026-12-01T00:00:00Z");
    show([connectVM({})], "admin");
    expect(host.textContent).not.toContain("Give a licence");
  });
});

describe("the values of a licence", () => {
  it("sends a file in base64 before a key, and nothing for an empty entry", async () => {
    const file = new File(["valid-licence\nlïne\n"], "connect.lic");
    expect(await licenceValues(INPUTS, { key: "IGNORED", file })).toEqual(
      { "license-file": "dmFsaWQtbGljZW5jZQpsw69uZQo=" });
    expect(await licenceValues(INPUTS, { key: "  KEY-1  ", file: null })).toEqual(
      { "license-key": "KEY-1" });
    expect(await licenceValues(INPUTS, NO_LICENCE)).toEqual({});
  });

  it("refuses a file that a host cannot take", async () => {
    const file = new File(["x".repeat(MAX_LICENCE_FILE + 1)], "big.lic");
    await expect(licenceValues(INPUTS, { key: "", file })).rejects.toThrow("at most 4096");
  });
});
