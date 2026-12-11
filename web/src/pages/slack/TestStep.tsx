import { useEffect, useState } from "react";
import { Button, InlineLoading, InlineNotification, Tile } from "@carbon/react";
import { ArrowLeft, Send } from "@carbon/icons-react";
import { apiPost, errorMessage } from "@/api/client";
import type { SlackChannel, SlackStatus } from "@/api/types";
import { ErrorNote } from "@/components/common";
import { clickOf, draftOver } from "@/pages/slack/slack";

interface Props {
  /** The ID of the check of the tokens, or "" to move the saved app to another channel. */
  draft: string;
  channel: SlackChannel;
  /** The newest state of Slack, which shows the click. */
  status: SlackStatus | null;
  onWaiting: (waiting: boolean) => void;
  onBack: () => void;
  onDone: () => void;
  onOver: () => void;
}

/**
 * Step 4: a test message with Confirm in the channel, the click on it, and then Save, which
 * turns the app on, or moves the saved app to the channel.
 */
export function TestStep({ draft, channel, status, onWaiting, onBack, onDone, onOver }: Props) {
  const [sentAt, setSentAt] = useState<string | null>(null);
  const [busy, setBusy] = useState<"test" | "save" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const clicked = sentAt === null ? null : clickOf(status, sentAt);
  useEffect(() => {
    onWaiting(sentAt !== null && clicked === null);
  }, [sentAt, clicked, onWaiting]);
  useEffect(() => () => onWaiting(false), [onWaiting]);
  const failed = (failure: unknown) => {
    if (draftOver(failure)) {
      onOver();
      return;
    }
    setError(errorMessage(failure));
  };
  const send = () => {
    setBusy("test");
    setError(null);
    apiPost<SlackStatus>("/settings/slack/test", { draft, channel: channel.id }).then(
      (answer) => setSentAt(answer.test?.sent_at ?? null), failed,
    ).finally(() => setBusy(null));
  };
  const save = () => {
    setBusy("save");
    setError(null);
    const saved = draft === ""
      ? apiPost<SlackStatus>("/settings/slack/channel", { channel: channel.id })
      : apiPost<SlackStatus>("/settings/slack/save", { draft, channel: channel.id });
    saved.then(onDone, failed).finally(() => setBusy(null));
  };
  const saveText = draft === "" ? `Move the app to #${channel.name}` : "Save";
  return (
    <Tile className="app-stack-tight">
      <h3 className="app-heading">Test and save</h3>
      <p>
        S.R.C. posts a test message with a Confirm button in #{channel.name}. Click Confirm in
        Slack: this page shows the click. Then save.
      </p>
      {sentAt !== null && clicked === null && (
        <InlineLoading description={`Waiting for a click on Confirm in #${channel.name}`} />
      )}
      {clicked !== null && (
        <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
          title="The app works in this channel." subtitle={clicked} />
      )}
      {error !== null && <ErrorNote title="Slack did not change." message={error} />}
      <div className="app-row">
        <Button size="sm" kind="ghost" renderIcon={ArrowLeft} disabled={busy !== null}
          onClick={onBack}>
          Another channel
        </Button>
        <Button size="sm" kind={clicked === null ? "primary" : "tertiary"} renderIcon={Send}
          disabled={busy !== null} onClick={send}>
          {busy === "test" ? "Sending" : sentAt === null ? "Send a test message" : "Send again"}
        </Button>
        <Button size="sm" disabled={busy !== null || clicked === null} onClick={save}>
          {busy === "save" ? "Saving" : saveText}
        </Button>
      </div>
    </Tile>
  );
}
