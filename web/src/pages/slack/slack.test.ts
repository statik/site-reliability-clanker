import { describe, expect, it } from "vitest";
import { ApiError } from "@/api/client";
import type { SlackChannel, SlackStatus } from "@/api/types";
import { channelUse, clickOf, connectedFor, draftOver, pickerOrder, timeLeft }
  from "@/pages/slack/slack";

function channel(change: Partial<SlackChannel>): SlackChannel {
  return { id: "C1", name: "changes", private: false, member: false, members: 3,
    shared: false, archived: false, ...change };
}

const STATUS: SlackStatus = { state: "connected", reconnects_24h: 0, writable: true };

describe("the channels of the picker", () => {
  it("offers Choose, Join, /invite or a refusal", () => {
    expect(channelUse(channel({ member: true }))).toBe("choose");
    expect(channelUse(channel({}))).toBe("join");
    expect(channelUse(channel({ private: true }))).toBe("invite");
    expect(channelUse(channel({ shared: true, member: true }))).toBe("refused");
  });

  it("lists the channels that can be used first, then by name", () => {
    const order = pickerOrder([
      channel({ id: "S", name: "partners", shared: true }),
      channel({ id: "J", name: "alpha" }),
      channel({ id: "M", name: "zulu", member: true }),
      channel({ id: "B", name: "beta", member: true }),
    ]);
    expect(order.map((row) => row.id)).toEqual(["B", "M", "J", "S"]);
  });
});

describe("the times of Slack", () => {
  it("counts down a check of the tokens and ends it at its end", () => {
    const expires = "2026-12-10T12:15:00.000Z";
    expect(timeLeft(expires, Date.parse("2026-12-10T12:00:28.000Z"))).toBe("14 min 32 s");
    expect(timeLeft(expires, Date.parse("2026-12-10T12:15:00.000Z"))).toBeNull();
    expect(timeLeft(expires, Date.parse("2026-12-10T12:16:00.000Z"))).toBeNull();
  });

  it("says for how long the connection is open", () => {
    const status = { ...STATUS, connected_since: "2026-12-10T10:00:00.000Z" };
    expect(connectedFor(status, Date.parse("2026-12-10T12:05:00.000Z"))).toBe("for 2 h 5 min");
    expect(connectedFor(STATUS, Date.now())).toBe("");
  });
});

describe("the click on a test message", () => {
  const test = { channel: "C1", sent_by: "Carol", sent_at: "2026-12-10T12:01:00.000Z",
    text: "Waiting for a click on Confirm in #changes" };

  it("is there only when somebody clicked the test that this page sent", () => {
    expect(clickOf(null, test.sent_at)).toBeNull();
    expect(clickOf({ ...STATUS, test }, test.sent_at)).toBeNull();
    const clicked = { ...test, clicked_by: "U0ALICE", text: "Click received from alice in acme" };
    expect(clickOf({ ...STATUS, test: clicked }, test.sent_at))
      .toBe("Click received from alice in acme");
    expect(clickOf({ ...STATUS, test: clicked }, "2026-12-10T12:00:00.000Z")).toBeNull();
  });
});

describe("a check of the tokens that is over", () => {
  it("is a 404 of the server, and no other failure", () => {
    expect(draftOver(new ApiError(404, "the check of the tokens is over"))).toBe(true);
    expect(draftOver(new ApiError(409, "Slack is not configured"))).toBe(false);
    expect(draftOver(new Error("network"))).toBe(false);
  });
});
