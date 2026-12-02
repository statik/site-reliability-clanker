// @vitest-environment happy-dom
import { act, useEffect } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LiveProvider, REOPEN_MS, useLive } from "@/state/live";
import type { LiveNotice } from "@/state/live";

type Listener = (event: unknown) => void;

/** A stand-in for the EventSource of the browser that the test drives. */
class FakeSource {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 2;
  static opened: FakeSource[] = [];
  readyState = FakeSource.CONNECTING;
  private readonly listeners = new Map<string, Listener[]>();

  constructor(readonly url: string) {
    FakeSource.opened.push(this);
  }

  addEventListener(type: string, listener: Listener): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
  }

  close(): void {
    this.readyState = FakeSource.CLOSED;
  }

  emit(type: string, readyState: number): void {
    this.readyState = readyState;
    for (const listener of this.listeners.get(type) ?? []) {
      listener({});
    }
  }
}

const notices: LiveNotice[] = [];

function Probe() {
  const { connected, subscribe } = useLive();
  useEffect(() => subscribe((notice) => notices.push(notice)), [subscribe]);
  return <span>{connected ? "live" : "down"}</span>;
}

let host: HTMLElement;
let root: Root;

function shown(): string {
  return host.textContent ?? "";
}

function source(index: number): FakeSource {
  const opened = FakeSource.opened[index];
  if (opened === undefined) {
    throw new Error(`no stream ${index} was opened`);
  }
  return opened;
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("EventSource", FakeSource);
  FakeSource.opened = [];
  notices.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<LiveProvider><Probe /></LiveProvider>));
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("LiveProvider", () => {
  it("opens a new stream after the browser gave up on one", () => {
    act(() => source(0).emit("open", FakeSource.OPEN));
    expect(shown()).toBe("live");
    // The core answers 503 while it connects again to its database: the browser stops.
    act(() => source(0).emit("error", FakeSource.CLOSED));
    expect(shown()).toBe("down");
    act(() => vi.advanceTimersByTime(REOPEN_MS));
    expect(FakeSource.opened).toHaveLength(2);
    act(() => source(1).emit("open", FakeSource.OPEN));
    expect(shown()).toBe("live");
    // The views load again: the stream missed the events of the outage.
    expect(notices).toEqual([null]);
  });

  it("leaves a reconnect that the browser makes itself to the browser", () => {
    act(() => source(0).emit("open", FakeSource.OPEN));
    act(() => source(0).emit("error", FakeSource.CONNECTING));
    act(() => vi.advanceTimersByTime(REOPEN_MS));
    expect(FakeSource.opened).toHaveLength(1);
  });
});
