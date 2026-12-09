import { useState } from "react";
import { Button, InlineNotification, Modal, ProgressBar, TextArea, TextInput, Tile }
  from "@carbon/react";
import { apiPost, errorMessage } from "@/api/client";
import { ACTION_LABEL, buildDecision } from "@/api/decision";
import type { DecisionAction, DecisionRequest } from "@/api/decision";
import type { WorkItem, WorkItemDetail } from "@/api/types";
import { AiMark, ErrorNote } from "@/components/common";
import { stateLabel } from "@/components/status";
import { formatTime, toLocalInput } from "@/lib/time";
import { useServerNow } from "@/state/clock";
import { UnverifiedTag } from "@/components/Unverified";
import { permissionRefusals } from "@/pages/workitem/Changes";
import { decisionGate, shownApprovers } from "@/pages/workitem/guide";
import { useSession } from "@/state/session";

interface Pending {
  action: DecisionAction;
  request: DecisionRequest;
}

function ApproverProgress({ detail }: { detail: WorkItemDetail }) {
  const names = shownApprovers(detail);
  const needed = detail.approvers_required;
  const { users } = useSession();
  if (detail.work_item.tier === "") {
    return <p>The tier, and with it the number of approvers, is set when the plan is saved.</p>;
  }
  if (needed === 0) {
    return <p>Policy requires no approver for this tier.</p>;
  }
  const shown = names.map((name) =>
    users.some((user) => user.name === name && user.self_declared) ? `${name} (unverified)` : name);
  const helper = shown.length === 0 ? "No approver yet" : `Approved by ${shown.join(", ")}`;
  return (
    <ProgressBar label={`${Math.min(names.length, needed)} of ${needed} approvers`}
      helperText={helper} value={Math.min(names.length, needed)} max={needed}
      status={names.length >= needed ? "finished" : "active"} />
  );
}

function ConfirmModal({ pending, workItem, refused, busy, onClose, onConfirm }: {
  pending: Pending | null;
  workItem: WorkItem;
  refused: number;
  busy: boolean;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const { user, userName } = useSession();
  const body = pending?.request.body;
  return (
    <Modal open={pending !== null} size="sm" danger={pending?.action === "reject"}
      modalLabel={`${workItem.id} · ${workItem.title}`}
      modalHeading={pending === null ? "" : `${ACTION_LABEL[pending.action]}?`}
      primaryButtonText={pending === null ? "Confirm" : ACTION_LABEL[pending.action]}
      secondaryButtonText="Cancel" primaryButtonDisabled={busy}
      onRequestClose={onClose} onRequestSubmit={onConfirm}>
      <div className="app-stack-tight">
        <p>
          You decide as {user?.display ?? userName} ({user?.role ?? "unknown role"})
          {user?.self_declared === true && <> <UnverifiedTag /></>}. The
          decision is recorded in the audit log against commit{" "}
          <span className="app-mono">{workItem.commit.slice(0, 10) || "none"}</span> and the
          hashes of the saved plans.
        </p>
        {body !== undefined && body.scheduled_for !== "" && (
          <p>The change will wait for the window at {formatTime(body.scheduled_for)}.</p>
        )}
        {body !== undefined && body.comment !== "" && <p>Comment: {body.comment}</p>}
        {pending?.action !== "reject" && refused > 0 && (
          <p>
            The IAM simulator refuses {refused} {refused === 1 ? "call" : "calls"} of this
            apply. See What changes.
          </p>
        )}
      </div>
    </Modal>
  );
}

const BUTTON_KIND = {
  approve: "primary",
  schedule: "secondary",
  request_changes: "tertiary",
  reject: "danger",
} as const;

/** Section 9 of the approval page: the decision, with a confirmation step. */
export function Decide({ detail, onDecided }: { detail: WorkItemDetail; onDecided: () => void }) {
  const item = detail.work_item;
  const now = useServerNow();
  const { user, asOf } = useSession();
  const [comment, setComment] = useState("");
  const [schedule, setSchedule] = useState("");
  const [pending, setPending] = useState<Pending | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const gate = decisionGate(detail, user?.role, user?.name);
  const refused = permissionRefusals((detail.plans ?? []).filter((plan) => !plan.superseded),
    detail.layer_previews ?? []).length;

  const start = (action: DecisionAction) => {
    setDone(null);
    try {
      setPending({ action, request: buildDecision(item.id, action, comment, schedule) });
      setError(null);
    } catch (problem) {
      setError(errorMessage(problem));
    }
  };
  const confirm = () => {
    if (pending === null) {
      return;
    }
    setBusy(true);
    apiPost<WorkItem>(pending.request.path, pending.request.body).then(
      (result) => {
        setDone(`Recorded: ${ACTION_LABEL[pending.action]}. State: ${stateLabel(result.state)}.`);
        setComment("");
        onDecided();
      },
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => {
      setBusy(false);
      setPending(null);
    });
  };

  return (
    <Tile className="app-stack">
      <ApproverProgress detail={detail} />
      {gate.note !== null && (
        <InlineNotification kind="info" lowContrast hideCloseButton className="app-note"
          title={gate.note.title} subtitle={gate.note.subtitle} />
      )}
      {gate.form !== "hidden" && (
        <>
          {item.explanation.if_deferred !== "" && (
            <div className="app-row">
              <AiMark source={item.explanation.source} what="consequence of deferring" />
              <p className="app-fill">
                <strong>If you leave it: </strong>{item.explanation.if_deferred}
              </p>
            </div>
          )}
          {refused > 0 && (
            <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
              title="The IAM simulator says this apply would be refused."
              subtitle="Read the refusals under What changes. You can still approve." />
          )}
          {asOf !== null && (
            <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
              title="You are viewing a past time." subtitle="A decision acts on the live state." />
          )}
          <TextArea id="decision-comment" labelText="Comment" rows={3} value={comment}
            disabled={gate.form === "disabled"}
            helperText="Required to request changes or to reject. Recorded with the decision."
            onChange={(event) => setComment(event.target.value)} />
          <TextInput id="decision-schedule" type="datetime-local" value={schedule}
            labelText="Maintenance window (for approve and schedule)" min={toLocalInput(now)}
            disabled={gate.form === "disabled"}
            helperText={`Your local zone. The server's time now is ${formatTime(now)}.`}
            onChange={(event) => setSchedule(event.target.value)} />
          <div className="app-row">
            {(Object.keys(ACTION_LABEL) as DecisionAction[]).map((action) => (
              <Button key={action} kind={BUTTON_KIND[action]}
                disabled={busy || !gate.open.includes(action)} onClick={() => start(action)}>
                {ACTION_LABEL[action]}
              </Button>
            ))}
          </div>
        </>
      )}
      {error !== null && <ErrorNote title="The decision was not recorded." message={error} />}
      {done !== null && (
        <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
          title={done} />
      )}
      <ConfirmModal pending={pending} workItem={item} refused={refused} busy={busy}
        onClose={() => setPending(null)} onConfirm={confirm} />
    </Tile>
  );
}
