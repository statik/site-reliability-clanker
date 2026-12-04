// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Role, Token, User } from "@/api/types";
import { mcpAddress, platformRemote, TokensSection } from "@/pages/TokensSection";

const post = vi.hoisted(() => vi.fn());
const remove = vi.hoisted(() => vi.fn());
const reload = vi.hoisted(() => vi.fn());
const api = vi.hoisted(() => ({ tokens: [] as unknown[] }));

vi.mock("@/api/client", () => ({
  apiPost: post,
  apiDelete: remove,
  errorMessage: (error: unknown) => (error instanceof Error ? error.message : String(error)),
}));
vi.mock("@/hooks/useApi", () => ({
  useApi: () => ({ data: api.tokens, error: null, status: null, loading: false, reload }),
}));

function person(role: Role): User {
  return { name: role, display: `The ${role}`, role, email: `${role}@example.com`,
    last_seen: "", self_declared: false };
}

const LAPTOP: Token = { id: 7, name: "laptop", kind: "personal", scope: "api",
  email: "approver@example.com", created_at: "2026-12-01T10:00:00.000Z",
  expires: "2026-12-31T10:00:00.000Z" };
const ASSISTANT: Token = { id: 8, name: "claude-code", kind: "personal", scope: "mcp",
  email: "approver@example.com", created_at: "2026-12-01T11:00:00.000Z",
  expires: "2026-12-08T11:00:00.000Z" };
const LOGIN: Token = { id: 3, name: "clanker login", kind: "device", scope: "api",
  email: "approver@example.com", created_at: "2026-12-01T09:00:00.000Z",
  expires: "2026-12-01T21:00:00.000Z" };

let host: HTMLElement;
let root: Root;

function show(role: Role): void {
  act(() => root.render(<TokensSection user={person(role)} />));
}

function button(label: string): HTMLButtonElement {
  const found = [...host.querySelectorAll("button")]
    .find((candidate) => candidate.textContent?.trim() === label);
  if (found === undefined) {
    throw new Error(`the page has no button ${label}`);
  }
  return found;
}

function headerTexts(): string[] {
  return [...host.querySelectorAll("thead th")].map((cell) => cell.textContent ?? "");
}

/** The text of each cell of the row of the token with this name. */
function rowOf(name: string): string[] {
  const row = [...host.querySelectorAll("tbody tr")]
    .find((candidate) => candidate.textContent?.includes(name) === true);
  if (row === undefined) {
    throw new Error(`the list has no token ${name}`);
  }
  return [...row.querySelectorAll("td")].map((cell) => cell.textContent ?? "");
}

async function click(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    await Promise.resolve();
  });
}

function type(selector: string, value: string): void {
  const field = host.querySelector<HTMLInputElement | HTMLSelectElement>(selector);
  if (field === null) {
    throw new Error(`the page has no field ${selector}`);
  }
  const prototype = field instanceof HTMLSelectElement ? HTMLSelectElement.prototype
    : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(prototype, "value")?.set;
  act(() => {
    setter?.call(field, value);
    field.dispatchEvent(new Event(field instanceof HTMLSelectElement ? "change" : "input",
      { bubbles: true }));
  });
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  post.mockReset();
  remove.mockReset();
  reload.mockReset();
  api.tokens = [ASSISTANT, LAPTOP, LOGIN];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the section Tokens for git, scripts and AI clients", () => {
  it("lists the tokens of the person with their kind, scope and end, and no person column",
    () => {
      show("approver");
      expect(host.textContent).toContain("Tokens for git, scripts and AI clients");
      expect(host.textContent).toContain("Your tokens");
      expect(headerTexts().some((text) => text.includes("Person"))).toBe(false);
      expect(headerTexts().some((text) => text.includes("Works on"))).toBe(true);
      expect(headerTexts()).toHaveLength(6);
      expect(rowOf("claude-code")).toContain("MCP server only");
      expect(rowOf("laptop")).toContain("API and git");
      expect(rowOf("clanker login")).toContain("API and git");
      const text = host.textContent ?? "";
      expect(text).toContain("Personal");
      expect(text).toContain("31 Dec 2026, 10:00 UTC");
    });

  it("shows an admin the person of each token", () => {
    show("admin");
    expect(host.textContent).toContain("The tokens of every person");
    expect(headerTexts().some((text) => text.includes("Person"))).toBe(true);
    expect(headerTexts()).toHaveLength(7);
    expect(host.textContent).toContain("approver@example.com");
  });

  it("makes a token for an AI client by default, which works only on the MCP server",
    async () => {
      post.mockResolvedValue({ token: { ...ASSISTANT, id: 9, name: "codex" }, secret: "s3cret" });
      show("approver");
      expect(host.querySelector<HTMLSelectElement>("#token-scope")?.value).toBe("mcp");
      expect(button("Make a token").disabled).toBe(true);
      type("#token-name", "codex");
      type("#token-days", "7");
      await click(button("Make a token"));
      expect(post).toHaveBeenCalledExactlyOnceWith("/tokens",
        { name: "codex", scope: "mcp", days: 7 });
      const text = host.textContent ?? "";
      expect(text).toContain("Copy it now. Nothing shows it again.");
      expect(text).toContain("s3cret");
      expect(text).toContain(mcpAddress(window.location.origin));
      expect(text).toContain("The API and git refuse this token.");
      expect(text).not.toContain(platformRemote(window.location.origin));
      expect(reload).toHaveBeenCalled();
    });

  it("makes a token for git and scripts with a name and a life, and shows its secret once",
    async () => {
      post.mockResolvedValue({ token: { ...LAPTOP, id: 9, name: "desktop" }, secret: "s3cret" });
      show("approver");
      type("#token-name", "desktop");
      type("#token-scope", "api");
      type("#token-days", "90");
      await click(button("Make a token"));
      expect(post).toHaveBeenCalledExactlyOnceWith("/tokens",
        { name: "desktop", scope: "api", days: 90 });
      const text = host.textContent ?? "";
      expect(text).toContain("s3cret");
      expect(text).toContain(platformRemote(window.location.origin));
      expect(text).not.toContain(mcpAddress(window.location.origin));
    });

  it("shows the refusal of the server when no token was made", async () => {
    post.mockRejectedValue(new Error("only a person signed in to the dashboard in a browser"));
    show("approver");
    type("#token-name", "ci");
    await click(button("Make a token"));
    expect(host.textContent).toContain("No token was made.");
    expect(host.textContent).toContain("signed in to the dashboard in a browser");
    expect(host.textContent).not.toContain("Copy it now");
  });

  it("revokes a token and loads the list again", async () => {
    remove.mockResolvedValue(LAPTOP);
    show("approver");
    const buttons = [...host.querySelectorAll("button")]
      .filter((candidate) => candidate.textContent?.trim() === "Revoke");
    expect(buttons).toHaveLength(3);
    await click(buttons[1] as HTMLButtonElement);
    expect(remove).toHaveBeenCalledExactlyOnceWith("/tokens/7");
    expect(reload).toHaveBeenCalled();
  });

  it("names the repository that git clones and the address of the MCP server", () => {
    expect(platformRemote("https://clanker.example")).toBe(
      "https://clanker.example/git/platform-live.git");
    expect(mcpAddress("https://clanker.example")).toBe("https://clanker.example/mcp");
  });
});
