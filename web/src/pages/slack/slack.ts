import { useEffect, useState } from "react";
import { ApiError } from "@/api/client";
import type { SlackChannel, SlackState, SlackStatus } from "@/api/types";
import { formatDuration } from "@/lib/time";

/** The look of each state of Slack: the status of the tag and its label. */
export const STATE_LOOK: Record<SlackState, { status: string; label: string }> = {
  not_configured: { status: "not deployed", label: "Not configured" },
  connecting: { status: "issued", label: "Connecting" },
  connected: { status: "ok", label: "Connected" },
  disconnected: { status: "down", label: "Disconnected" },
};

/** Why the actions are off when the control plane does not write its Slack settings. */
export const NOT_WRITABLE = "This control plane does not write its Slack settings: it has " +
  "no store for them, or its environment sets one of them, which wins at each start. " +
  "Change CLANKER_SLACK_BOT_TOKEN, CLANKER_SLACK_APP_TOKEN and CLANKER_SLACK_CHANNEL where " +
  "they are set, and restart the control plane.";

/**
 * What a person can do with a channel of the picker: choose a channel where the app is a
 * member, let the app join a public channel, invite the app to a private channel in Slack,
 * or nothing for a channel of Slack Connect, which the settings refuse.
 */
export type ChannelUse = "choose" | "join" | "invite" | "refused";

export function channelUse(channel: SlackChannel): ChannelUse {
  if (channel.shared) {
    return "refused";
  }
  if (channel.member) {
    return "choose";
  }
  return channel.private ? "invite" : "join";
}

/** The channels of the picker: the ones that a person can use first, then by name. */
export function pickerOrder(channels: SlackChannel[]): SlackChannel[] {
  const rank: Record<ChannelUse, number> = { choose: 0, join: 1, invite: 2, refused: 3 };
  return channels.toSorted((a, b) =>
    rank[channelUse(a)] - rank[channelUse(b)] || a.name.localeCompare(b.name));
}

/**
 * The time left on a check of the tokens, such as "14 min 32 s", or null when it is over.
 * The server sets the end with its own clock, not with the virtual clock of the simulator,
 * so the browser's clock is the one to compare it with.
 */
export function timeLeft(expires: string, nowMs: number): string | null {
  const left = new Date(expires).getTime() - nowMs;
  return left > 0 ? formatDuration(left) : null;
}

/** Says for how long the connection is open, such as "for 2 h 5 min", or "" with none. */
export function connectedFor(status: SlackStatus, nowMs: number): string {
  if (status.connected_since === undefined) {
    return "";
  }
  return `for ${formatDuration(Math.max(0, nowMs - new Date(status.connected_since).getTime()))}`;
}

/**
 * The text of the click on the test message that was sent at sentAt, or null while nobody
 * clicked it. A test that another person sent later is not this one.
 */
export function clickOf(status: SlackStatus | null, sentAt: string): string | null {
  const test = status?.test;
  if (test?.sent_at !== sentAt || test.clicked_by === undefined) {
    return null;
  }
  return test.text;
}

/** Says whether a failure of the server means that the check of the tokens is over. */
export function draftOver(failure: unknown): boolean {
  return failure instanceof ApiError && failure.status === 404;
}

/** The browser's clock, each second, for the times of the connection and of a check. */
export function useSecond(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, []);
  return now;
}
