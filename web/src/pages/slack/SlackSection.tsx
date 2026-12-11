import { useState } from "react";
import { Button, InlineNotification, Modal, Tile } from "@carbon/react";
import { Edit, Renew, TrashCan } from "@carbon/icons-react";
import { apiPost, errorMessage } from "@/api/client";
import type { SlackDisconnect, SlackStatus, User } from "@/api/types";
import { ErrorNote, Loaded, Section } from "@/components/common";
import { StatusTag } from "@/components/status";
import { useApi } from "@/hooks/useApi";
import { connectedFor, NOT_WRITABLE, STATE_LOOK, useSecond } from "@/pages/slack/slack";
import { SlackSetup } from "@/pages/slack/SlackSetup";
import type { SetupMode } from "@/pages/slack/SlackSetup";

/** How often the status loads again while a test waits for its click, and otherwise. */
const WAIT_POLL_MS = 2000;
const POLL_MS = 15_000;

function Fact({ label, children }: { label: string; children: string }) {
  return (
    <p>
      <span className="app-label">{label}</span> {children}
    </p>
  );
}

/** The state of the Slack app: what every signed-in person sees. */
export function SlackStatusView({ status, now }: { status: SlackStatus; now: number }) {
  const look = STATE_LOOK[status.state];
  const configured = status.state !== "not_configured";
  return (
    <Tile className="app-stack-tight">
      <div className="app-row app-spread">
        <h3 className="app-heading">Slack app</h3>
        <StatusTag status={look.status} label={look.label} size="sm" />
      </div>
      {!configured && (
        <p>
          No Slack app is set up. Requests for approval go to the Slack webhook, if this
          control plane has one.
        </p>
      )}
      {configured && (
        <>
          <Fact label="Workspace">{status.workspace ?? status.workspace_id ?? "Not known"}</Fact>
          <Fact label="Channel">
            {status.channel_name === undefined ? status.channel ?? "" : `#${status.channel_name}`}
          </Fact>
          <Fact label="Connection">
            {status.state === "connected" ? `Open ${connectedFor(status, now)}` : look.label}
          </Fact>
          <Fact label="Reconnects in 24 hours">{String(status.reconnects_24h)}</Fact>
        </>
      )}
      {status.last_error !== undefined && (
        <ErrorNote title="The last error of the Slack app" message={status.last_error} />
      )}
      {status.warning !== undefined && (
        <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
          title="Another connection" subtitle={status.warning} />
      )}
      {!status.writable && <p className="app-secondary">{NOT_WRITABLE}</p>}
    </Tile>
  );
}

/** Asks before Disconnect, then says what became of the two tokens. */
function DisconnectModal({ onClose, onDone }: {
  onClose: () => void;
  onDone: (answer: SlackDisconnect) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const disconnect = () => {
    setBusy(true);
    setError(null);
    apiPost<SlackDisconnect>("/settings/slack/disconnect", {}).then(onDone,
      (failure: unknown) => setError(errorMessage(failure))).finally(() => setBusy(false));
  };
  return (
    <Modal open danger size="sm" modalHeading="Disconnect Slack?"
      primaryButtonText={busy ? "Disconnecting" : "Disconnect"} secondaryButtonText="Cancel"
      primaryButtonDisabled={busy} onRequestClose={onClose} onRequestSubmit={disconnect}>
      <div className="app-stack-tight">
        <p>
          The control plane stops the Slack app, revokes its bot token in Slack and clears
          its Slack settings. Requests for approval go to the Slack webhook again, if there
          is one.
        </p>
        {error !== null && <ErrorNote title="Slack is still connected." message={error} />}
      </div>
    </Modal>
  );
}

function DisconnectedNote({ answer }: { answer: SlackDisconnect }) {
  return (
    <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
      title="Slack is disconnected." subtitle={`The bot token: ${answer.revoked}.`}>
      <p>{answer.app_token}</p>
    </InlineNotification>
  );
}

/** The actions on a Slack app that is set up, or the reason that they are off. */
function Actions({ writable, onAction }: {
  writable: boolean;
  onAction: (action: SetupMode | "disconnect") => void;
}) {
  return (
    <div className="app-row">
      <Button size="sm" kind="tertiary" renderIcon={Edit} disabled={!writable}
        onClick={() => onAction("channel")}>
        Change channel
      </Button>
      <Button size="sm" kind="tertiary" renderIcon={Renew} disabled={!writable}
        onClick={() => onAction("replace")}>
        Replace tokens
      </Button>
      <Button size="sm" kind="danger--tertiary" renderIcon={TrashCan} disabled={!writable}
        onClick={() => onAction("disconnect")}>
        Disconnect
      </Button>
    </div>
  );
}

/** The admin's part: the setup, or the actions on the app that is set up. */
function AdminPart({ status, reload, onWaiting }: {
  status: SlackStatus;
  reload: () => void;
  onWaiting: (waiting: boolean) => void;
}) {
  const [action, setAction] = useState<SetupMode | "disconnect" | null>(null);
  const [disconnected, setDisconnected] = useState<SlackDisconnect | null>(null);
  const finish = () => {
    setAction(null);
    onWaiting(false);
    reload();
  };
  if (status.state === "not_configured" && action === null) {
    return (
      <>
        {disconnected !== null && <DisconnectedNote answer={disconnected} />}
        {status.writable && (
          <SlackSetup mode="setup" status={status} onWaiting={onWaiting} onDone={finish} />
        )}
      </>
    );
  }
  if (action === "channel" || action === "replace") {
    return (
      <SlackSetup mode={action} status={status} onWaiting={onWaiting} onDone={finish}
        onCancel={finish} />
    );
  }
  return (
    <>
      <Actions writable={status.writable} onAction={(next) => {
        setDisconnected(null);
        setAction(next);
      }} />
      {action === "disconnect" && (
        <DisconnectModal onClose={() => setAction(null)} onDone={(answer) => {
          setDisconnected(answer);
          finish();
        }} />
      )}
    </>
  );
}

/**
 * The section "Slack": the state of the Slack app for every signed-in person, and for an
 * admin the setup of the app, or Change channel, Replace tokens and Disconnect.
 */
export function SlackSection({ user }: { user: User | null }) {
  const [waiting, setWaiting] = useState(false);
  const status = useApi<SlackStatus>("/settings/slack", {
    live: (event) => event.type.startsWith("chat.slack_"),
    pollMs: waiting ? WAIT_POLL_MS : POLL_MS,
    ignoreAsOf: true,
  });
  const now = useSecond();
  const admin = user?.role === "admin";
  return (
    <Section title="Slack">
      <Loaded state={status} what="the state of Slack">
        {(data) => (
          <>
            <SlackStatusView status={data} now={now} />
            {admin && <AdminPart status={data} reload={status.reload} onWaiting={setWaiting} />}
            {!admin && (
              <p className="app-secondary">An admin sets up and changes the Slack app here.</p>
            )}
          </>
        )}
      </Loaded>
    </Section>
  );
}
