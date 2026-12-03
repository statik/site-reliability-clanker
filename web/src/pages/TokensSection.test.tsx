// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Role, Token, User } from "@/api/types";
import { platformRemote, TokensSection } from "@/pages/TokensSection";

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

const LAPTOP: Token = { id: 7, name: "laptop", kind: "personal", email: "approver@example.com",
  created_at: "2026-12-01T10:00:00.000Z", expires: "2026-12-31T10:00:00.000Z" };
const LOGIN: Token = { id: 3, name: "clanker login", kind: "device",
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
  api.tokens = [LAPTOP, LOGIN];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the section Tokens for git and scripts", () => {
  it("lists the tokens of the person with their kind and end, and no person column", () => {
    show("approver");
    expect(host.textContent).toContain("Your tokens");
    expect(headerTexts().some((text) => text.includes("Person"))).toBe(false);
    expect(headerTexts()).toHaveLength(5);
    const text = host.textContent ?? "";
    expect(text).toContain("laptop");
    expect(text).toContain("Personal");
    expect(text).toContain("clanker login");
    expect(text).toContain("31 Dec 2026, 10:00 UTC");
  });

  it("shows an admin the person of each token", () => {
    show("admin");
    expect(host.textContent).toContain("The tokens of every person");
    expect(headerTexts().some((text) => text.includes("Person"))).toBe(true);
    expect(headerTexts()).toHaveLength(6);
    expect(host.textContent).toContain("approver@example.com");
  });

  it("makes a token with a name and a life, and shows its secret once", async () => {
    post.mockResolvedValue({ token: { ...LAPTOP, id: 8, name: "desktop" }, secret: "s3cret" });
    show("approver");
    expect(button("Make a token").disabled).toBe(true);
    type("#token-name", "desktop");
    type("#token-days", "90");
    await click(button("Make a token"));
    expect(post).toHaveBeenCalledExactlyOnceWith("/tokens", { name: "desktop", days: 90 });
    const text = host.textContent ?? "";
    expect(text).toContain("Copy it now. Nothing shows it again.");
    expect(text).toContain("s3cret");
    expect(text).toContain(platformRemote(window.location.origin));
    expect(reload).toHaveBeenCalled();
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
    expect(buttons).toHaveLength(2);
    await click(buttons[0] as HTMLButtonElement);
    expect(remove).toHaveBeenCalledExactlyOnceWith("/tokens/7");
    expect(reload).toHaveBeenCalled();
  });

  it("names the repository that git clones", () => {
    expect(platformRemote("https://clanker.example")).toBe(
      "https://clanker.example/git/platform-live.git");
  });
});
