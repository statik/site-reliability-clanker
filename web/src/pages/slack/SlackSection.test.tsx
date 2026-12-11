// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/api/client";
import type { Role, SlackStatus, User } from "@/api/types";
import { NOT_WRITABLE } from "@/pages/slack/slack";
import { SlackSection } from "@/pages/slack/SlackSection";

const post = vi.hoisted(() => vi.fn());
const reload = vi.hoisted(() => vi.fn());
const api = vi.hoisted(() => ({ status: null as unknown, paths: [] as string[] }));

vi.mock("@/api/client", async (importOriginal) => ({
  ...await importOriginal<object>(), apiPost: post }));
vi.mock("@/hooks/useApi", () => ({
  useApi: (path: string) => {
    api.paths.push(path);
    if (path === "/settings/slack/manifest") {
      return { data: { manifest: {}, create_url: "https://api.slack.com/apps?new_app=1" },
        error: null, status: null, loading: false, reload };
    }
    return { data: api.status, error: null, status: null, loading: false, reload };
  },
}));

const CONNECTED: SlackStatus = { state: "connected", workspace: "Acme", workspace_id: "T0ACME",
  app: "A0FAKE", bot_user: "U0BOT", bot_name: "src", channel: "C0CHANGES",
  channel_name: "changes", connected_since: new Date(Date.now() - 125 * 60_000).toISOString(),
  reconnects_24h: 2, writable: true };
const NOT_SET: SlackStatus = { state: "not_configured", reconnects_24h: 0, writable: true };

function person(role: Role): User {
  return { name: role, display: `The ${role}`, role, email: "", last_seen: "",
    self_declared: false };
}

let host: HTMLElement;
let root: Root;

function show(status: SlackStatus, role: Role): void {
  api.status = status;
  act(() => root.render(<SlackSection user={person(role)} />));
}

function buttons(): HTMLButtonElement[] {
  return [...document.querySelectorAll("button")];
}

function button(label: string, within: ParentNode = host): HTMLButtonElement {
  const found = [...within.querySelectorAll("button")]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`the page has no button ${label}`);
  }
  return found;
}

async function click(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    await Promise.resolve();
  });
}

/** Clicks Disconnect, then Disconnect in the dialog. */
async function disconnect(): Promise<void> {
  await click(button("Disconnect"));
  const dialog = document.querySelector(".cds--modal");
  if (dialog === null) {
    throw new Error("Disconnect opened no dialog");
  }
  expect(dialog.textContent).toContain("revokes its bot token");
  await click(button("Disconnect", dialog));
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  post.mockReset();
  reload.mockReset();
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

describe("the state of Slack", () => {
  it("shows the workspace, the channel, the connection and the reconnects to a viewer",
    () => {
      show({ ...CONNECTED, last_error: "Slack closed the connection",
        warning: "Slack counts 2 Socket Mode connections" }, "viewer");
      const text = host.textContent ?? "";
      for (const want of ["Connected", "Acme", "#changes", "Open for 2 h 5 min",
        "Reconnects in 24 hours 2", "Slack closed the connection",
        "Slack counts 2 Socket Mode connections", "An admin sets up"]) {
        expect(text).toContain(want);
      }
      expect(buttons().map((found) => found.textContent?.trim())).not.toContain("Disconnect");
      expect(api.paths).not.toContain("/settings/slack/manifest");
    });

  it("shows no setup to an approver of a control plane with no Slack app", () => {
    show(NOT_SET, "approver");
    expect(host.textContent).toContain("Not configured");
    expect(host.textContent).not.toContain("Set up the Slack app");
  });
});

describe("the admin's part", () => {
  it("starts the setup on a control plane with no Slack app", () => {
    show(NOT_SET, "admin");
    expect(host.textContent).toContain("Set up the Slack app");
    expect(host.textContent).toContain("Create the Slack app");
  });

  it("offers Change channel and Replace tokens, and Cancel goes back", async () => {
    post.mockResolvedValue({ channels: [], more: false });
    show(CONNECTED, "admin");
    await click(button("Change channel"));
    expect(host.textContent).toContain("Change the channel");
    await click(button("Cancel"));
    await click(button("Replace tokens"));
    expect(host.textContent).toContain("Replace the tokens");
    expect(host.querySelector("#slack-bot-token")).not.toBeNull();
  });

  it("turns the actions off and says why when the settings cannot be written", () => {
    show({ ...CONNECTED, writable: false }, "admin");
    expect(host.textContent).toContain(NOT_WRITABLE);
    for (const label of ["Change channel", "Replace tokens", "Disconnect"]) {
      expect(button(label).disabled).toBe(true);
    }
    show({ ...NOT_SET, writable: false }, "admin");
    expect(host.textContent).toContain(NOT_WRITABLE);
    expect(host.textContent).not.toContain("Set up the Slack app");
  });
});

describe("Disconnect", () => {
  it("asks first, then says what became of the bot token and the app-level token",
    async () => {
      post.mockResolvedValue({ status: NOT_SET, revoked: "revoked",
        app_token: "Slack documents no method that revokes an app-level token" });
      show(CONNECTED, "admin");
      await disconnect();
      expect(post).toHaveBeenCalledWith("/settings/slack/disconnect", {});
      expect(reload).toHaveBeenCalled();
      show(NOT_SET, "admin");
      expect(host.textContent).toContain("The bot token: revoked.");
      expect(host.textContent).toContain("no method that revokes an app-level token");
    });

  it("keeps the dialog with the reason when the server refuses (409)", async () => {
    post.mockRejectedValue(new ApiError(409, "Slack is not configured"));
    show(CONNECTED, "admin");
    await disconnect();
    expect(document.querySelector(".cds--modal")?.textContent)
      .toContain("Slack is not configured");
    expect(reload).not.toHaveBeenCalled();
  });
});
