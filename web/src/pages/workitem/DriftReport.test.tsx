// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DriftDetail, Role, WorkItemDetail } from "@/api/types";
import { DriftReport } from "@/pages/workitem/DriftReport";
import { testDetail } from "@/pages/workitem/testDetail";

const client = vi.hoisted(() => ({ post: vi.fn() }));
const session = vi.hoisted(() => ({ role: "approver" as Role }));

vi.mock("@/api/client", () => ({
  apiPost: client.post,
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/state/session", () => ({
  useSession: () => ({ user: { name: "alice", role: session.role }, asOf: null }),
}));

const DRIFT: DriftDetail = {
  keepable: true,
  approvers: { "WI-0003": ["alice", "bob"] },
  report: {
    env: "local", work_item: "WI-0009", commit: "c0ffee",
    unexpected: [
      { id: "u1", layer: "40-platform", kind: "Namespace", name: "paperboat", field: "label",
        key: "policy.example.com/owner", environment: "payments", code: "",
        changed_by: ["policy-engine"], keepable: true },
      { id: "u2", layer: "40-platform", kind: "ConfigMap", namespace: "clanker-platform",
        name: "policy", field: "attribute", detail: "data.retention: 1 → 7",
        changed_by: ["kubectl-edit"] },
      { id: "u3", layer: "40-platform", kind: "Secret", namespace: "clanker-observe",
        name: "collector", field: "annotation", key: "example.com/hash" },
    ],
    delegated: [
      { id: "d1", layer: "40-platform", kind: "Namespace", name: "clanker-gateway",
        field: "label", key: "team", environment: "blue", owner: "kyverno",
        reason: "The policy adds the team label.", work_item: "WI-0003",
        changed_by: ["kyverno"] },
    ],
    notes: ["30-data: the runner read no field managers and no delegated keys"],
  },
};

function drift(state = "AwaitingApproval"): WorkItemDetail {
  return testDetail({ id: "WI-0009", kind: "drift", state, layers: ["40-platform"],
    title: "Drift check and reconciliation" }, { drift: DRIFT });
}

let host: HTMLElement;
let root: Root;
let changed: number;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  session.role = "approver";
  changed = 0;
  client.post.mockReset();
  client.post.mockResolvedValue({ work_item: "WI-0010" });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function show(detail: WorkItemDetail): void {
  act(() => root.render(<MemoryRouter>
    <DriftReport detail={detail} onChanged={() => { changed += 1; }} />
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

function enter(id: string, value: string): void {
  const field = host.querySelector(`#${id}`);
  if (!(field instanceof HTMLTextAreaElement || field instanceof HTMLInputElement)) {
    throw new Error(`the page has no field ${id}`);
  }
  const prototype = Object.getPrototypeOf(field) as object;
  act(() => {
    Object.getOwnPropertyDescriptor(prototype, "value")?.set?.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function check(id: string): void {
  const box = host.querySelector(`#drift-${id}`);
  if (!(box instanceof HTMLInputElement)) {
    throw new Error(`the page has no check box for ${id}`);
  }
  act(() => box.click());
}

async function click(label: string): Promise<void> {
  await act(async () => {
    button(label).click();
    await Promise.resolve();
  });
}

describe("the drift report", () => {
  it("names each difference with its manager, and what another tool owns", () => {
    show(drift());
    const text = host.textContent ?? "";
    expect(text).toContain("Namespace paperboat: label policy.example.com/owner");
    expect(text).toContain("In the environment: payments");
    expect(text).toContain("Changed by policy-engine.");
    expect(text).toContain("ConfigMap clanker-platform/policy: data.retention: 1 → 7");
    expect(text).toContain("(not shown)");
    expect(text).toContain("owned by kyverno");
    expect(text).toContain("approved by alice, bob");
    expect(text).toContain("the runner read no field managers");
    expect(host.querySelector("#drift-u2")).toBeNull();
  });

  it("keeps a chosen label only with a reason", async () => {
    show(drift());
    expect(button("Keep this change").disabled).toBe(true);
    check("u1");
    expect(button("Keep this change").disabled).toBe(true);
    enter("WI-0009-drift-reason", "The security policy needs the owner label");
    await click("Keep this change");
    expect(client.post).toHaveBeenCalledExactlyOnceWith("/environments/local/drift/keep",
      { work_item: "WI-0009", differences: ["u1"],
        reason: "The security policy needs the owner label" });
    expect(changed).toBe(1);
    expect(host.textContent).toContain("Pull request opened.");
    expect(host.textContent).toContain("Open WI-0010");
  });

  it("does not keep an annotation that the core cannot write, but delegates it", async () => {
    show(drift());
    check("u1");
    check("u3");
    enter("WI-0009-drift-reason", "Kyverno owns these");
    expect(button("Keep this change").disabled).toBe(true);
    enter("WI-0009-drift-owner", " kyverno ");
    await click("Delegate to another owner");
    expect(client.post).toHaveBeenCalledExactlyOnceWith(
      "/environments/local/drift/delegations",
      { owner: "kyverno", reason: "Kyverno owns these",
        labels: ["policy.example.com/owner"], annotations: ["example.com/hash"], secrets: [],
        drift: "WI-0009" });
  });

  it("keeps the note of the pull request after the reconciliation ended", async () => {
    let detail = drift();
    act(() => root.render(<MemoryRouter>
      <DriftReport detail={detail} onChanged={() => { detail = drift("Rejected"); }} />
    </MemoryRouter>));
    check("u1");
    enter("WI-0009-drift-reason", "needed");
    await click("Keep this change");
    act(() => root.render(<MemoryRouter>
      <DriftReport detail={detail} onChanged={() => undefined} />
    </MemoryRouter>));
    expect(host.querySelectorAll("button")).toHaveLength(0);
    expect(host.textContent).toContain("Open WI-0010");
  });

  it("names a supplied Secret once, with its reason as a sentence", () => {
    const detail = drift();
    detail.drift?.report.delegated.push({ id: "d2", layer: "40-platform", kind: "Secret",
      namespace: "gatehouse", name: "gatehouse-inputs", field: "secret",
      environment: "present", owner: "external-secrets", reason: "The token comes from a vault",
      work_item: "WI-0004", changed_by: ["external-secrets"] });
    show(detail);
    expect(host.textContent).toContain("Secret gatehouse/gatehouse-inputs (present): owned by " +
      "external-secrets. The token comes from a vault. Changed by external-secrets.");
  });

  it("offers no action to a viewer or after the decision", () => {
    session.role = "viewer";
    show(drift());
    expect(host.querySelectorAll("button")).toHaveLength(0);
    session.role = "approver";
    show(drift("Rejected"));
    expect(host.querySelectorAll("button")).toHaveLength(0);
    expect(host.textContent).toContain("owned by kyverno");
  });
});
