import { useCallback, useEffect, useState } from "react";
import { Button, InlineLoading, InlineNotification, Tag, Tile } from "@carbon/react";
import { Renew } from "@carbon/icons-react";
import { apiPost, errorMessage } from "@/api/client";
import type { SlackChannel, SlackChannels } from "@/api/types";
import { ErrorNote } from "@/components/common";
import { SimpleTable } from "@/components/SimpleTable";
import type { Column } from "@/components/SimpleTable";
import { channelUse, draftOver, pickerOrder } from "@/pages/slack/slack";

interface Props {
  /** The ID of the check of the tokens, or "" for the saved app. */
  draft: string;
  /** The handle of the bot user, for /invite. */
  botName: string;
  /** The channel of the saved app, or "". */
  current: string;
  onChoose: (channel: SlackChannel) => void;
  /** The server says that the check of the tokens is over. */
  onOver: () => void;
}

function nameOf(channel: SlackChannel): string {
  return `#${channel.name}${channel.private ? " (private)" : ""}`;
}

/** What a row of the picker offers: Choose, Join, the /invite command, or a refusal. */
function ChannelAction({ channel, botName, joining, onChoose, onJoin }: {
  channel: SlackChannel;
  botName: string;
  joining: string | null;
  onChoose: (channel: SlackChannel) => void;
  onJoin: (channel: SlackChannel) => void;
}) {
  switch (channelUse(channel)) {
    case "choose":
      return <Button size="sm" kind="ghost" onClick={() => onChoose(channel)}>Choose</Button>;
    case "join":
      return (
        <Button size="sm" kind="ghost" disabled={joining !== null} onClick={() => onJoin(channel)}>
          {joining === channel.id ? "Joining" : "Join"}
        </Button>
      );
    case "invite":
      return <span className="app-mono">/invite @{botName}</span>;
    case "refused":
      return <Tag type="red" size="sm">Slack Connect: refused</Tag>;
  }
}

/**
 * Step 3: the channels that the app sees, with their members. The app posts only in a
 * channel where it is a member: it joins a public channel here, and a person invites it to a
 * private one in Slack. A channel shared with another organization is refused.
 */
export function ChannelStep({ draft, botName, current, onChoose, onOver }: Props) {
  const [list, setList] = useState<SlackChannels | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [joining, setJoining] = useState<string | null>(null);
  const failed = useCallback((failure: unknown) => {
    if (draftOver(failure)) {
      onOver();
      return;
    }
    setError(errorMessage(failure));
  }, [onOver]);
  const load = useCallback(() => {
    apiPost<SlackChannels>("/settings/slack/channels", { draft }).then((answer) => {
      setList(answer);
      setError(null);
    }, failed);
  }, [draft, failed]);
  useEffect(load, [load]);
  const join = (channel: SlackChannel) => {
    setJoining(channel.id);
    setError(null);
    apiPost<SlackChannel>("/settings/slack/join", { draft, channel: channel.id }).then(
      (joined) => setList((shown) => shown === null ? shown : { ...shown,
        channels: shown.channels.map((row) => (row.id === joined.id ? joined : row)) }),
      failed,
    ).finally(() => setJoining(null));
  };
  const columns: Column<SlackChannel>[] = [
    { key: "name", header: "Channel", value: nameOf,
      render: (row) => (row.id === current ? `${nameOf(row)}, now` : nameOf(row)) },
    { key: "members", header: "Members", value: (row) => row.members },
    { key: "use", header: "", value: (row) => channelUse(row),
      render: (row) => (
        <ChannelAction channel={row} botName={botName} joining={joining} onChoose={onChoose}
          onJoin={join} />
      ) },
  ];
  return (
    <Tile className="app-stack-tight">
      <h3 className="app-heading">Choose the channel</h3>
      <p>
        The app posts the requests for approval in one channel, where it must be a member. For
        a private channel, type <span className="app-mono">/invite @{botName}</span> in the
        channel in Slack, then Refresh.
      </p>
      {error !== null && <ErrorNote title="The channels did not load." message={error} />}
      {list === null && error === null && <InlineLoading description="Loading the channels" />}
      {list !== null && (
        <SimpleTable title="Channels" rows={pickerOrder(list.channels)} rowId={(row) => row.id}
          columns={columns} size="sm" empty="The app sees no channel." />
      )}
      {list?.more === true && (
        <InlineNotification kind="info" lowContrast hideCloseButton className="app-note"
          title="The workspace has more channels than this list."
          subtitle="Invite the app to the channel in Slack, then Refresh." />
      )}
      <div className="app-row">
        <Button size="sm" kind="tertiary" renderIcon={Renew} onClick={load}>Refresh</Button>
      </div>
    </Tile>
  );
}
