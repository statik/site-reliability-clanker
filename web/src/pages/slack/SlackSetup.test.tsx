// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/api/client";
import type { SlackChannel, SlackDraft, SlackStatus } from "@/api/types";
import { MANIFEST_FILE } from "@/pages/slack/CreateStep";
import { SlackSetup } from "@/pages/slack/SlackSetup";
import type { SetupMode } from "@/pages/slack/SlackSetup";

const post = vi.hoisted(() => vi.fn());
const api = vi.hoisted(() => ({ manifest: null as unknown }));

vi.mock("@/api/client", async (importOriginal) => ({
  ...await importOriginal<object>(), apiPost: post }));
vi.mock("@/hooks/useApi", () => ({ useApi: () => api.manifest }));

const LINK = "https://api.slack.com/apps?new_app=1&manifest_json=%7B%7D";
const SENT = "2026-12-10T12:01:00.000Z";
const NOT_SET: SlackStatus = { state: "not_configured", reconnects_24h: 0, writable: true };

function channel(id: string, name: string, change: Partial<SlackChannel> = {}): SlackChannel {
  return { id, name, private: false, member: false, members: 5, shared: false,
    archived: false, ...change };
}

const CHANNELS = [
  channel("C0CHANGES", "changes", { member: true, members: 4 }),
  channel("C0GENERAL", "general", { members: 12 }),
  channel("C0PARTNERS", "partners", { shared: true, members: 30 }),
  channel("G0PRIVATE", "ops-private", { private: true, member: true, members: 3 }),
];

function draft(expires = "2099-01-01T00:00:00.000Z", warning?: string): SlackDraft {
  return { draft: "d1", workspace: "Acme", workspace_id: "T0ACME", app: "A0FAKE",
    bot_user: "U0BOT", bot_name: "src", connections: 1, expires,
    ...(warning === undefined ? {} : { warning }) };
}

/** The answers of the server by path: a value, or an ApiError that the request fails with. */
let answers: Record<string, unknown> = {};
let host: HTMLElement;
let root: Root;
const waiting = vi.fn();
const done = vi.fn();

function show(mode: SetupMode, status: SlackStatus = NOT_SET): void {
  act(() => root.render(
    <SlackSetup mode={mode} status={status} onWaiting={waiting} onDone={done} />));
}

function button(label: string): HTMLButtonElement {
  const found = [...host.querySelectorAll("button")]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`the page has no button ${label}: ${host.textContent ?? ""}`);
  }
  return found;
}

async function click(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    await Promise.resolve();
  });
}

function type(selector: string, value: string): void {
  const field = host.querySelector<HTMLInputElement>(selector);
  if (field === null) {
    throw new Error(`the page has no field ${selector}`);
  }
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

/** Pastes two tokens and checks them. */
async function checkTokens(): Promise<void> {
  type("#slack-bot-token", "xoxb-1");
  type("#slack-app-token", "xapp-1");
  await click(button("Check"));
}

function calls(path: string): unknown[] {
  return post.mock.calls.filter((call) => call[0] === path).map((call) => call[1]);
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  post.mockReset();
  waiting.mockReset();
  done.mockReset();
  answers = { "/settings/slack/check": draft(), "/settings/slack/channels":
    { channels: CHANNELS, more: false } };
  post.mockImplementation((path: string) => {
    const answer = answers[path];
    return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
  });
  api.manifest = { data: { manifest: { display_information: { name: "S.R.C. local" } },
    create_url: LINK }, error: null, status: null, loading: false, reload: vi.fn() };
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("the step Create", () => {
  it("shows the manifest, the link that creates the app, and the download", async () => {
    const made = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:manifest");
    vi.spyOn(URL, "revokeObjectURL").mockReturnValue(undefined);
    const saved = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function
      (this: HTMLAnchorElement) {
      expect(this.download).toBe(MANIFEST_FILE);
    });
    show("setup");
    expect(host.textContent).toContain('"name": "S.R.C. local"');
    const link = [...host.querySelectorAll("a")]
      .find((anchor) => anchor.textContent?.includes("Create the Slack app") === true);
    expect(link?.getAttribute("href")).toBe(LINK);
    expect(link?.getAttribute("target")).toBe("_blank");
    expect(link?.getAttribute("rel")).toBe("noopener noreferrer");
    await click(button("Download the manifest"));
    expect(made).toHaveBeenCalledOnce();
    expect(saved).toHaveBeenCalledOnce();
    await click(button("Next: install and paste the tokens"));
    expect(host.querySelector("#slack-bot-token")).not.toBeNull();
  });
});

describe("the step Install and paste", () => {
  it("checks the tokens only when both are pasted, and shows what Slack says", async () => {
    show("replace");
    expect(button("Check").disabled).toBe(true);
    answers["/settings/slack/check"] = new ApiError(400, "the bot token must start with xoxb-");
    await checkTokens();
    expect(host.textContent).toContain("The tokens were not accepted.");
    expect(host.textContent).toContain("must start with xoxb-");
    answers["/settings/slack/check"] = draft(undefined, "Slack counts 2 connections");
    await click(button("Check"));
    expect(calls("/settings/slack/check").at(-1)).toEqual({ bot_token: "xoxb-1",
      app_token: "xapp-1" });
    const text = host.textContent ?? "";
    expect(text).toContain("Acme");
    expect(text).toContain("A0FAKE");
    expect(text).toContain("@src (U0BOT)");
    expect(text).toContain("Slack counts 2 connections");
    expect(text).toContain("Choose the channel");
  });

  it("shows a refusal of the role of the person (403)", async () => {
    answers["/settings/slack/check"] = new ApiError(403, "this action needs one of: admin");
    show("replace");
    await checkTokens();
    expect(host.textContent).toContain("needs one of: admin");
    expect(host.textContent).not.toContain("Choose the channel");
  });
});

/** The text of the row of a channel of the picker. */
function rowOf(name: string): string {
  const row = [...host.querySelectorAll("tbody tr")]
    .find((candidate) => candidate.textContent?.includes(`#${name}`) === true);
  if (row === undefined) {
    throw new Error(`the picker has no channel ${name}`);
  }
  return row.textContent ?? "";
}

function rowButton(name: string, label: string): HTMLButtonElement {
  const row = [...host.querySelectorAll("tbody tr")]
    .find((candidate) => candidate.textContent?.includes(`#${name}`) === true);
  const found = [...(row?.querySelectorAll("button") ?? [])]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`the channel ${name} has no button ${label}`);
  }
  return found;
}

describe("the step Channel", () => {
  it("offers Choose, Join and /invite, and refuses a Slack Connect channel", async () => {
    show("replace");
    await checkTokens();
    expect(calls("/settings/slack/channels")).toEqual([{ draft: "d1" }]);
    expect(rowOf("changes")).toContain("Choose");
    expect(rowOf("ops-private (private)")).toContain("Choose");
    expect(rowOf("partners")).toContain("Slack Connect: refused");
    expect(rowOf("partners")).not.toContain("Choose");
    expect(host.textContent).toContain("/invite @src");
    answers["/settings/slack/join"] = { ...CHANNELS[1], member: true };
    await click(rowButton("general", "Join"));
    expect(calls("/settings/slack/join")).toEqual([{ draft: "d1", channel: "C0GENERAL" }]);
    expect(rowOf("general")).toContain("Choose");
    await click(button("Refresh"));
    expect(calls("/settings/slack/channels")).toHaveLength(2);
  });

  it("goes back to the paste step when the server says that the check is over", async () => {
    answers["/settings/slack/channels"] = new ApiError(404, "the check of the tokens is over");
    show("replace");
    await checkTokens();
    expect(host.textContent).toContain("The check of the tokens is over.");
    expect(host.querySelector("#slack-bot-token")).not.toBeNull();
  });
});

describe("the step Test and save", () => {
  it("saves only after the click on the test message", async () => {
    show("replace");
    await checkTokens();
    await click(rowButton("changes", "Choose"));
    expect(button("Save").disabled).toBe(true);
    answers["/settings/slack/test"] = { ...NOT_SET, test: { channel: "C0CHANGES",
      sent_by: "Carol", sent_at: SENT, text: "Waiting for a click on Confirm in #changes" } };
    await click(button("Send a test message"));
    expect(calls("/settings/slack/test")).toEqual([{ draft: "d1", channel: "C0CHANGES" }]);
    expect(host.textContent).toContain("Waiting for a click on Confirm in #changes");
    expect(waiting).toHaveBeenLastCalledWith(true);
    show("replace", { ...NOT_SET, test: { channel: "C0CHANGES", sent_by: "Carol",
      sent_at: SENT, clicked_by: "U0ALICE", text: "Click received from alice in acme" } });
    expect(host.textContent).toContain("Click received from alice in acme");
    expect(waiting).toHaveBeenLastCalledWith(false);
    answers["/settings/slack/save"] = new ApiError(409, "the control plane is still starting");
    await click(button("Save"));
    expect(host.textContent).toContain("the control plane is still starting");
    expect(done).not.toHaveBeenCalled();
    answers["/settings/slack/save"] = { ...NOT_SET, state: "connected" };
    await click(button("Save"));
    expect(calls("/settings/slack/save").at(-1)).toEqual({ draft: "d1", channel: "C0CHANGES" });
    expect(done).toHaveBeenCalledOnce();
  });

  it("moves the saved app with no draft to another channel", async () => {
    const saved = { ...NOT_SET, state: "connected" as const, channel: "C0CHANGES",
      bot_name: "src" };
    show("channel", saved);
    await act(async () => Promise.resolve());
    expect(calls("/settings/slack/channels")).toEqual([{ draft: "" }]);
    expect(rowOf("changes")).toContain("#changes, now");
    await click(rowButton("ops-private (private)", "Choose"));
    answers["/settings/slack/test"] = { ...saved, test: { channel: "G0PRIVATE",
      sent_by: "Carol", sent_at: SENT, text: "" } };
    await click(button("Send a test message"));
    expect(calls("/settings/slack/test")).toEqual([{ draft: "", channel: "G0PRIVATE" }]);
    show("channel", { ...saved, test: { channel: "G0PRIVATE", sent_by: "Carol", sent_at: SENT,
      clicked_by: "U0ALICE", text: "Click received from alice in acme" } });
    answers["/settings/slack/channel"] = { ...saved, channel: "G0PRIVATE" };
    await click(button("Move the app to #ops-private"));
    expect(calls("/settings/slack/channel")).toEqual([{ channel: "G0PRIVATE" }]);
    expect(calls("/settings/slack/save")).toEqual([]);
    expect(done).toHaveBeenCalledOnce();
  });
});

describe("the clock of the check of the tokens", () => {
  it("counts down, and at its end goes back to the paste step", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    vi.setSystemTime(new Date("2026-12-10T12:00:00.000Z"));
    answers["/settings/slack/check"] = draft("2026-12-10T12:00:03.000Z");
    show("replace");
    await checkTokens();
    expect(host.textContent).toContain("lasts 3 s more");
    act(() => vi.advanceTimersByTime(4000));
    expect(host.textContent).toContain("The check of the tokens is over.");
    expect(host.textContent).not.toContain("Choose the channel");
    expect(host.querySelector("#slack-bot-token")).not.toBeNull();
  });
});
