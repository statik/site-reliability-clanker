// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Role, User, VersionInfo } from "@/api/types";
import { ReleaseNoticeView } from "@/components/ReleaseNotice";

const NOTES = "https://github.com/statik/site-reliability-clanker/releases/tag/v0.5.0";

const NEWER: VersionInfo = {
  version: "v0.4.0",
  newer_release: { latest: "v0.5.0", running: "v0.4.0", url: NOTES },
};

function person(role: Role): User {
  return { name: role, display: `The ${role}`, role, email: "", last_seen: "",
    self_declared: false };
}

let host: HTMLElement;
let root: Root;

function show(info: VersionInfo | null, user: User | null): string {
  act(() => root.render(<ReleaseNoticeView info={info} user={user} />));
  return host.textContent ?? "";
}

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

describe("the notice of a newer release", () => {
  it("tells an admin the versions, the release notes and how to upgrade", () => {
    const text = show(NEWER, person("admin"));
    expect(text).toContain("S.R.C. v0.5.0 is out. The control plane runs v0.4.0.");
    expect(text).toContain("Check for Updates…");
    expect(text).toContain("clanker install");
    const link = host.querySelector("a");
    expect(link?.textContent).toBe("Release notes");
    expect(link?.getAttribute("href")).toBe(NOTES);
    expect(link?.getAttribute("rel")).toBe("noopener noreferrer");
  });

  it("shows nothing when no newer release is out", () => {
    expect(show({ version: "v0.5.0" }, person("admin"))).toBe("");
    expect(show(null, person("admin"))).toBe("");
  });

  it("shows nothing to a person who is not an admin", () => {
    for (const role of ["approver", "viewer"] as const) {
      expect(show(NEWER, person(role))).toBe("");
    }
    expect(show(NEWER, null)).toBe("");
  });
});
