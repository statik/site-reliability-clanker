import { useState } from "react";
import { Button, Checkbox, InlineNotification, TextArea, TextInput, Tile } from "@carbon/react";
import { apiPost, errorMessage } from "@/api/client";
import type { DriftDetail, DriftDifference, WorkItemDetail } from "@/api/types";
import { ErrorNote, WorkItemLink } from "@/components/common";
import { useSession } from "@/state/session";

/** Names the object of a line of a drift report, such as "Namespace paperboat". */
export function objectName(d: DriftDifference): string {
  if (d.field === "output") {
    return d.layer;
  }
  const name = d.namespace ? `${d.namespace}/${d.name ?? ""}` : d.name ?? d.address ?? "";
  return `${d.kind ?? ""} ${name}`.trim();
}

/** Says what differs on the object: a label or an annotation, or the line of the plan. */
export function whatDiffers(d: DriftDifference): string {
  if (d.field === "label" || d.field === "annotation") {
    return `${d.field} ${d.key ?? ""}`;
  }
  if (d.field === "secret") {
    return "the whole Secret";
  }
  return d.detail ?? d.key ?? "";
}

/** The value of a label or an annotation. The report has no value of an annotation of an
 * object that is not a namespace: it can hold a copy of the data of a Secret. */
function value(d: DriftDifference, text: string | undefined): string {
  if (d.field === "annotation" && d.kind !== "Namespace") {
    return "(not shown)";
  }
  return text === undefined || text === "" ? "(not set)" : text;
}

/** A difference that a person can choose: a label or an annotation, to keep or delegate. */
function choosable(d: DriftDifference): boolean {
  return d.field === "label" || d.field === "annotation";
}

function Differences({ rows, chosen, choose, open }: {
  rows: DriftDifference[];
  chosen: string[];
  choose: (id: string, on: boolean) => void;
  open: boolean;
}) {
  if (rows.length === 0) {
    return <p className="app-secondary">The environment matches the code.</p>;
  }
  return (
    <div className="app-stack-tight">
      {rows.map((d) => (
        <Tile key={d.id} className="app-stack-tight">
            {open && choosable(d) ? (
              <Checkbox id={`drift-${d.id}`} checked={chosen.includes(d.id)}
                labelText={`${objectName(d)}: ${whatDiffers(d)}`}
                onChange={(_, { checked }) => choose(d.id, checked)} />
            ) : (
              <p className="app-label">{objectName(d)}: {whatDiffers(d)}</p>
            )}
            {choosable(d) && (
              <p className="app-prose">
                In the environment: <span className="app-mono">{value(d, d.environment)}</span>
                {" · "}In the code: <span className="app-mono">{value(d, d.code)}</span>
              </p>
            )}
            <p className="app-secondary">
              {d.changed_by && d.changed_by.length > 0
                ? `Changed by ${d.changed_by.join(", ")}.`
                : "Kubernetes names no other field manager."}
              {" "}{d.keepable ? "Keep this change can write it into the code." : ""}
            </p>
        </Tile>
      ))}
    </div>
  );
}

/** Ends a text from the report with a full stop. */
function sentence(text: string | undefined): string {
  const trimmed = (text ?? "").trim();
  return trimmed === "" || /[.!?]$/.test(trimmed) ? trimmed : `${trimmed}.`;
}

/** The keys and Secrets that another tool owns: the plans do not change them. */
function Delegated({ drift }: { drift: DriftDetail }) {
  const rows = drift.report.delegated;
  if (rows.length === 0) {
    return null;
  }
  return (
    <div className="app-stack-tight">
      <p className="app-label">Owned by another tool</p>
      <ul className="app-prose">
        {rows.map((d) => {
          const approvers = drift.approvers[d.work_item ?? ""] ?? [];
          return (
            <li key={d.id}>
              {d.field === "secret" ? objectName(d) : `${whatDiffers(d)} of ${objectName(d)}`}
              {d.environment ? ` (${d.environment})` : ""}: owned by <strong>{d.owner}</strong>.
              {" "}{sentence(d.reason)}{d.detail ? ` ${sentence(d.detail)}` : ""}
              {d.changed_by && d.changed_by.length > 0 &&
                ` Changed by ${d.changed_by.join(", ")}.`}
              {d.work_item && (
                <> Delegated in <WorkItemLink id={d.work_item}>{d.work_item}</WorkItemLink>
                  {approvers.length > 0 ? `, approved by ${approvers.join(", ")}` : ""}.</>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function Actions({ detail, chosen, onOpened }: {
  detail: WorkItemDetail;
  chosen: DriftDifference[];
  /** Gets the work item of the pull request that an action opened. */
  onOpened: (workItem: string) => void;
}) {
  const [reason, setReason] = useState("");
  const [owner, setOwner] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const item = detail.work_item;
  const act = (path: string, body: unknown) => {
    setBusy(true);
    setError(null);
    apiPost<{ work_item: string }>(`/environments/${encodeURIComponent(item.env)}/${path}`,
      body).then(
      (answer) => onOpened(answer.work_item),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  const keepable = chosen.length > 0 && chosen.every((d) => d.keepable === true);
  const keys = (field: string) => chosen.filter((d) => d.field === field)
    .map((d) => d.key ?? "");
  const blank = reason.trim() === "";
  return (
    <div className="app-stack-tight">
      <p className="app-prose">
        To reconcile, approve this work item in section 9: its plan puts the code back. To keep
        or delegate, choose the labels and annotations above. Both open a pull request that needs
        approval, and end this reconciliation.
      </p>
      <TextArea id={`${item.id}-drift-reason`} labelText="Why?" rows={2} value={reason}
        onChange={(event) => setReason(event.target.value)} />
      <div className="app-row">
        <Button kind="secondary" size="md" disabled={busy || blank || !keepable}
          onClick={() => act("drift/keep", { work_item: item.id,
            differences: chosen.map((d) => d.id), reason })}>
          Keep this change
        </Button>
      </div>
      <TextInput id={`${item.id}-drift-owner`} labelText="Delegate to the tool"
        placeholder="For example kyverno or external-secrets" value={owner}
        onChange={(event) => setOwner(event.target.value)} />
      <div className="app-row">
        <Button kind="secondary" size="md"
          disabled={busy || blank || owner.trim() === "" || chosen.length === 0}
          onClick={() => act("drift/delegations", { owner: owner.trim(), reason,
            labels: keys("label"), annotations: keys("annotation"), secrets: [],
            drift: item.id })}>
          Delegate to another owner
        </Button>
      </div>
      {error !== null && <ErrorNote title="The server refused." message={error} />}
    </div>
  );
}

/**
 * The drift report of a drift check: each difference from the code with the field manager
 * that changed it, and what another tool owns. While the check waits for a decision, an
 * approver or an admin can keep chosen labels and annotations in the code or delegate them.
 */
export function DriftReport({ detail, onChanged }: {
  detail: WorkItemDetail;
  onChanged: () => void;
}) {
  const { user, asOf } = useSession();
  const [chosen, setChosen] = useState<string[]>([]);
  const [opened, setOpened] = useState<string | null>(null);
  const drift = detail.drift;
  if (drift === undefined) {
    return <p className="app-secondary">The drift check has no report yet.</p>;
  }
  const rows = drift.report.unexpected;
  const open = detail.work_item.state === "AwaitingApproval" && asOf === null &&
    (user?.role === "approver" || user?.role === "admin") && rows.some(choosable);
  const choose = (id: string, on: boolean) => setChosen((now) =>
    on ? [...now, id] : now.filter((other) => other !== id));
  return (
    <div className="app-stack">
      <Differences rows={rows} chosen={chosen} choose={choose} open={open} />
      <Delegated drift={drift} />
      {(drift.report.notes ?? []).map((note) => (
        <p key={note} className="app-secondary">{note}</p>
      ))}
      {open && (
        <Actions detail={detail} chosen={rows.filter((d) => chosen.includes(d.id))}
          onOpened={(workItem) => {
            setOpened(workItem);
            onChanged();
          }} />
      )}
      {opened !== null && (
        <div className="app-stack-tight">
          <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
            title="Pull request opened."
            subtitle={`${opened} ends this reconciliation and waits for approval.`} />
          <p><WorkItemLink id={opened}>Open {opened}</WorkItemLink></p>
        </div>
      )}
    </div>
  );
}
