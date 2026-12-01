// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it } from "vitest";
import type { AuditEvent, WorkItem } from "@/api/types";
import { Failure } from "@/pages/workitem/Failure";

const reason = "AWS refused iam:TagRole (authorization abcdefghijklmnopqrstuvwxy in us-east-1):\n" +
  "  explicit deny: iam:TagRole on arn:aws:iam::000000000000:role/clanker-workload/test-env/r";

function event(type: string, data: Record<string, unknown>, seq = 1): AuditEvent {
  return { seq, ts: "2026-11-30T12:00:00Z", wall_ts: "", type, actor: "runner",
    summary: "Apply of 20-cluster failed", data, prev_hash: "", hash: "" };
}

function textOf(state: string, events: AuditEvent[]): string {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  const item = { id: "WI-0001", state } as WorkItem;
  const host = document.createElement("div");
  act(() => createRoot(host).render(<Failure item={item} events={events} />));
  return host.textContent ?? "";
}

it("shows the reasons of the denials of the last failed job before its error", () => {
  const text = textOf("Failed", [
    event("plan.failed", { error: "an older failure" }, 1),
    event("apply.failed", { error: "tofu apply: exit status 1", denials: [reason] }, 2),
  ]);
  expect(text).toContain("Apply of 20-cluster failed");
  expect(text).toContain("The cloud denied access.");
  expect(text).toContain("explicit deny: iam:TagRole");
  expect(text.indexOf("explicit deny")).toBeLessThan(text.indexOf("tofu apply: exit status 1"));
  expect(text).not.toContain("an older failure");
});

it("shows nothing for a failed job without denials, as on the local target", () => {
  expect(textOf("Failed", [event("plan.failed", { error: "tofu plan: exit status 1" })])).toBe("");
  expect(textOf("Failed", [event("plan.failed", { error: "x", denials: [] })])).toBe("");
});

it("shows nothing for a work item that did not fail or has no failed job", () => {
  const failed = [event("apply.failed", { error: "x", denials: [reason] })];
  expect(textOf("Done", failed)).toBe("");
  expect(textOf("Failed", [event("verify.failed", { reason: "x" })])).toBe("");
});
