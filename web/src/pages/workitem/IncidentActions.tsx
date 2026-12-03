import { useState } from "react";
import { Button, InlineNotification, Select, SelectItem, TextArea } from "@carbon/react";
import { apiPost, errorMessage } from "@/api/client";
import type { AuditEvent, IncidentOffer, Role, RunbookDefinition, WorkItemDetail }
  from "@/api/types";
import { AppLink, ErrorNote, WorkItemLink } from "@/components/common";
import { formatTime } from "@/lib/time";
import { useSession } from "@/state/session";

/**
 * The events that record what the investigator, people and the Author did for an incident,
 * each with the field of the work item that it links.
 */
const FOLLOW_UPS: Record<string, string> = {
  "incident.escalated": "",
  "incident.runbook_started": "run",
  "incident.debug_session_opened": "session",
  "incident.change_requested": "",
  "incident.change_proposed": "change",
  "agent.failed": "",
};

/** Says why the person cannot act on the incident now, or "" when the person can. */
export function incidentRefusal(offer: IncidentOffer, role: Role | undefined,
  pastTime: boolean): string {
  if (pastTime) {
    return "You are viewing a past time. An action acts on the live state.";
  }
  if (role !== undefined && !offer.roles.includes(role)) {
    return `You have the role ${role}. This needs the role ${offer.roles.join(" or ")}.`;
  }
  return "";
}

/** The parameters of a runbook, each set to the first value that its input permits. */
function firstValues(runbook: RunbookDefinition | undefined): Record<string, string> {
  const params: Record<string, string> = {};
  for (const [name, field] of Object.entries(runbook?.inputs ?? {})) {
    params[name] = field.values?.[0] ?? "";
  }
  return params;
}

interface ActionProps {
  id: string;
  /** Why the person cannot act, or "". */
  refusal: string;
  /** Sends the action and loads the page again when it is done. */
  act: (path: string, body: unknown, done: string) => void;
  busy: boolean;
}

function Resolve({ id, refusal, act, busy }: ActionProps) {
  const [note, setNote] = useState("");
  return (
    <div className="app-stack-tight">
      <TextArea id={`${id}-resolve-note`} labelText="Resolve: why is nothing more needed?"
        placeholder="For example: transient during a deployment" rows={2} value={note}
        disabled={refusal !== ""} onChange={(event) => setNote(event.target.value)} />
      <div className="app-row">
        <Button kind="primary" size="md" disabled={busy || refusal !== "" || note.trim() === ""}
          onClick={() => act("resolve", { note }, "The incident is resolved.")}>
          Resolve
        </Button>
      </div>
    </div>
  );
}

function RunRunbook({ id, refusal, act, busy, runbooks }: ActionProps & {
  runbooks: RunbookDefinition[];
}) {
  // The choice of the person, while its runbook is still in the list. The list can change
  // while the page is open, when somebody signs or revokes a standing approval.
  const [picked, setPicked] = useState<{ name: string; params: Record<string, string> }>();
  const chosen = runbooks.find((runbook) => runbook.name === picked?.name) ?? runbooks[0];
  const name = chosen?.name ?? "";
  const params = picked?.name === name ? picked.params : firstValues(chosen);
  if (chosen === undefined) {
    return (
      <p className="app-secondary">
        No routine runbook can run now: none has a standing approval. An approver or an admin
        signs one on the <AppLink to="/runbooks">Runbooks page</AppLink>.
      </p>
    );
  }
  const pick = (other: string) => {
    setPicked({ name: other,
      params: firstValues(runbooks.find((runbook) => runbook.name === other)) });
  };
  return (
    <div className="app-stack-tight">
      <Select id={`${id}-runbook`} labelText="Run a routine runbook on this environment"
        value={name} disabled={refusal !== ""} onChange={(event) => pick(event.target.value)}>
        {runbooks.map((runbook) => (
          <SelectItem key={runbook.name} value={runbook.name}
            text={`${runbook.title ?? runbook.name}: ${runbook.description}`} />
        ))}
      </Select>
      {Object.entries(chosen?.inputs ?? {}).map(([input, field]) => (
        <Select key={input} id={`${id}-runbook-${input}`}
          labelText={`${input}: ${field.description}`} value={params[input] ?? ""}
          disabled={refusal !== ""}
          onChange={(event) => setPicked({ name,
            params: { ...params, [input]: event.target.value } })}>
          {(field.values ?? []).map((value) => (
            <SelectItem key={value} value={value} text={value} />
          ))}
        </Select>
      ))}
      <div className="app-row">
        <Button kind="secondary" size="md" disabled={busy || refusal !== ""}
          onClick={() => act("runbook", { runbook: name, params },
            `Runbook ${name} starts under its standing approval.`)}>
          Run the runbook
        </Button>
      </div>
    </div>
  );
}

function ProposeChange({ id, refusal, act, busy }: ActionProps) {
  const [note, setNote] = useState("");
  return (
    <div className="app-stack-tight">
      <TextArea id={`${id}-change-note`}
        labelText="Propose a change: what should change? (optional)"
        helperText="The Author drafts a pull request. The change needs approval like every change."
        rows={2} value={note} disabled={refusal !== ""}
        onChange={(event) => setNote(event.target.value)} />
      <div className="app-row">
        <Button kind="secondary" size="md" disabled={busy || refusal !== ""}
          onClick={() => act("propose-change", { note },
            "The Author drafts a change.")}>
          Propose a change
        </Button>
      </div>
    </div>
  );
}

/**
 * One line for each step that people or the Author took for an incident, with a link to the
 * work item of the step.
 */
export function IncidentSteps({ events }: { events: AuditEvent[] }) {
  const steps = events.filter((event) => event.type in FOLLOW_UPS);
  if (steps.length === 0) {
    return null;
  }
  return (
    <div className="app-stack-tight">
      <p className="app-label">Steps taken for this incident</p>
      <ul className="app-prose">
        {steps.map((event) => {
          const field = FOLLOW_UPS[event.type] ?? "";
          const linked = field === "" ? undefined : event.data?.[field];
          return (
            <li key={event.seq}>
              {formatTime(event.ts)} · {event.actor}: {event.summary}
              {typeof linked === "string" && linked !== "" && (
                <> · <WorkItemLink id={linked}>Open {linked}</WorkItemLink></>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/**
 * The actions of an incident that needs a human, for an approver or an admin: resolve it with
 * a note, run a routine runbook, open a debug session, or ask the Author to propose a change.
 * Each action is recorded on the incident and listed by IncidentSteps; only Resolve ends it.
 */
export function IncidentActions({ detail, onChanged }: {
  detail: WorkItemDetail;
  onChanged: () => void;
}) {
  const { user, asOf } = useSession();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const offer = detail.incident;
  if (offer === undefined || !offer.possible) {
    return null;
  }
  const id = detail.work_item.id;
  const refusal = incidentRefusal(offer, user?.role, asOf !== null);
  const act = (action: string, body: unknown, text: string) => {
    setBusy(true);
    setError(null);
    setDone(null);
    apiPost(`/work-items/${encodeURIComponent(id)}/${action}`, body).then(
      () => {
        setDone(text);
        onChanged();
      },
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  const props = { id, refusal, act, busy };
  return (
    <div className="app-stack">
      {refusal !== "" && <p className="app-secondary">{refusal}</p>}
      <Resolve {...props} />
      <RunRunbook {...props} runbooks={offer.runbooks ?? []} />
      <div className="app-stack-tight">
        <p className="app-label">
          Open a debug session: it reads the environment and changes nothing.
        </p>
        <div className="app-row">
          <Button kind="secondary" size="md" disabled={busy || refusal !== ""}
            onClick={() => act("debug-session", {}, "The debug session runs.")}>
            Open a debug session
          </Button>
        </div>
      </div>
      <ProposeChange {...props} />
      {error !== null && <ErrorNote title="The server refused." message={error} />}
      {done !== null && (
        <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
          title="Done." subtitle={`${done} Section 1 lists each step taken.`} />
      )}
    </div>
  );
}
