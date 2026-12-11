import { useCallback, useState } from "react";
import { Button, InlineNotification, ProgressIndicator, ProgressStep, Tile } from "@carbon/react";
import type { SlackChannel, SlackDraft, SlackStatus } from "@/api/types";
import { ChannelStep } from "@/pages/slack/ChannelStep";
import { CreateStep, PasteStep } from "@/pages/slack/CreateStep";
import { timeLeft, useSecond } from "@/pages/slack/slack";
import { TestStep } from "@/pages/slack/TestStep";

/**
 * What the admin does: set up a new app, replace the tokens of the saved app (a new check),
 * or move the saved app to another channel.
 */
export type SetupMode = "setup" | "replace" | "channel";

type Step = "create" | "paste" | "channel" | "test";

const STEPS: Record<SetupMode, Step[]> = {
  setup: ["create", "paste", "channel", "test"],
  replace: ["paste", "channel", "test"],
  channel: ["channel", "test"],
};

const STEP_LABELS: Record<Step, string> = {
  create: "Create",
  paste: "Install and paste",
  channel: "Channel",
  test: "Test and save",
};

const TITLES: Record<SetupMode, string> = {
  setup: "Set up the Slack app",
  replace: "Replace the tokens",
  channel: "Change the channel",
};

/** What Check said of the tokens, and how long the check lasts. */
function DraftSummary({ draft, left }: { draft: SlackDraft; left: string }) {
  return (
    <Tile className="app-stack-tight">
      <p>
        <span className="app-label">Workspace</span> {draft.workspace}
        {" "}<span className="app-label">App</span> {draft.app}
        {" "}<span className="app-label">Bot user</span> @{draft.bot_name} ({draft.bot_user})
      </p>
      <p className="app-secondary">
        The check of the tokens lasts {left} more. After that, paste the tokens again.
      </p>
      {draft.warning !== undefined && (
        <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
          title="Another connection" subtitle={draft.warning} />
      )}
    </Tile>
  );
}

interface Props {
  mode: SetupMode;
  status: SlackStatus;
  onWaiting: (waiting: boolean) => void;
  onDone: () => void;
  onCancel?: () => void;
}

/** The steps that set up the Slack app, replace its tokens or change its channel. */
export function SlackSetup({ mode, status, onWaiting, onDone, onCancel }: Props) {
  const steps = STEPS[mode];
  const first = steps[0] ?? "paste";
  // After the check of the tokens is over, the setup starts again where the tokens are pasted.
  const restart: Step = mode === "channel" ? first : "paste";
  const [step, setStep] = useState<Step>(first);
  const [draft, setDraft] = useState<SlackDraft | null>(null);
  const [channel, setChannel] = useState<SlackChannel | null>(null);
  const [expired, setExpired] = useState(false);
  const now = useSecond();
  const left = draft === null ? null : timeLeft(draft.expires, now);
  // The clock of the check ran out: the check is over, as if the server had said so.
  const ranOut = draft !== null && left === null;
  const shown = ranOut ? restart : step;
  const over = useCallback(() => {
    setDraft(null);
    setChannel(null);
    setExpired(true);
    setStep(restart);
  }, [restart]);
  const draftID = ranOut ? "" : draft?.draft ?? "";
  const botName = draft?.bot_name ?? status.bot_name ?? "app";
  return (
    <section className="app-stack-tight" aria-label={TITLES[mode]}>
      <h3 className="app-heading">{TITLES[mode]}</h3>
      <ProgressIndicator currentIndex={steps.indexOf(shown)} spaceEqually>
        {steps.map((each) => <ProgressStep key={each} label={STEP_LABELS[each]} />)}
      </ProgressIndicator>
      {draft !== null && left !== null && <DraftSummary draft={draft} left={left} />}
      {shown === "create" && <CreateStep onNext={() => setStep("paste")} />}
      {shown === "paste" && (
        <PasteStep expired={expired || ranOut} onChecked={(checked) => {
          setDraft(checked);
          setExpired(false);
          setStep("channel");
        }} />
      )}
      {shown === "channel" && (
        <ChannelStep draft={draftID} botName={botName} current={status.channel ?? ""}
          onOver={over} onChoose={(chosen) => {
            setChannel(chosen);
            setStep("test");
          }} />
      )}
      {shown === "test" && channel !== null && (
        <TestStep draft={draftID} channel={channel} status={status} onWaiting={onWaiting}
          onBack={() => setStep("channel")} onDone={onDone} onOver={over} />
      )}
      {onCancel !== undefined && (
        <div className="app-row">
          <Button size="sm" kind="ghost" onClick={onCancel}>Cancel</Button>
        </div>
      )}
    </section>
  );
}
