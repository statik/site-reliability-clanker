import { useState } from "react";
import { Button, InlineNotification, Tile } from "@carbon/react";
import { useNavigate } from "react-router-dom";
import { apiPost, errorMessage } from "@/api/client";
import type { Role, WorkItem, WorkItemDetail } from "@/api/types";
import { AppLink, ErrorNote } from "@/components/common";
import { stateLabel } from "@/components/status";
import { DEBUG_ROLES, nextStep } from "@/pages/workitem/guide";
import { IncidentActions } from "@/pages/workitem/IncidentActions";
import type { NextAction } from "@/pages/workitem/guide";
import { useSession } from "@/state/session";

interface Offer {
  label: string;
  roles: Role[];
  path: string;
  body: unknown;
}

function offerFor(action: NextAction, detail: WorkItemDetail): Offer {
  const item = detail.work_item;
  if (action === "run-again") {
    return { label: "Run again", roles: detail.run_again.roles,
      path: `/work-items/${encodeURIComponent(item.id)}/run-again`, body: {} };
  }
  if (action === "verify-again") {
    return { label: "Verify again", roles: detail.verify_again.roles,
      path: `/work-items/${encodeURIComponent(item.id)}/verify-again`, body: {} };
  }
  return { label: "Open a debug session", roles: DEBUG_ROLES, path: "/debug-sessions",
    body: { env: item.env,
      reason: `why ${item.id} ended ${stateLabel(item.state).toLowerCase()}` } };
}

/** Says why the person cannot take the offer, or "" when the person can. */
function refusalFor(offer: Offer, role: Role | undefined, pastTime: boolean): string {
  if (pastTime) {
    return "You are viewing a past time. An action acts on the live state.";
  }
  if (role !== undefined && !offer.roles.includes(role)) {
    return `You have the role ${role}. This needs the role ${offer.roles.join(" or ")}.`;
  }
  return "";
}

interface ActionProps {
  action: NextAction;
  detail: WorkItemDetail;
  kind: "primary" | "secondary";
  /** Loads the page again when the action changed this work item. */
  onChanged: () => void;
}

/**
 * The button of a next step. It opens the new work item when the server made one, and loads
 * the page again when the server changed this work item.
 */
function ActionButton({ action, detail, kind, onChanged }: ActionProps) {
  const { user, asOf } = useSession();
  const navigate = useNavigate();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const offer = offerFor(action, detail);
  const refusal = refusalFor(offer, user?.role, asOf !== null);
  const take = () => {
    setBusy(true);
    setError(null);
    apiPost<WorkItem>(offer.path, offer.body).then(
      (answered) => answered.id === detail.work_item.id ? onChanged()
        : navigate(`/work/${encodeURIComponent(answered.id)}`),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  return (
    <div className="app-stack-tight">
      <div className="app-row">
        <Button kind={kind} size="md" disabled={busy || refusal !== ""} onClick={take}>
          {offer.label}
        </Button>
        {refusal !== "" && <span className="app-secondary">{refusal}</span>}
      </div>
      {error !== null && <ErrorNote title={`${offer.label}: the server refused.`} message={error} />}
    </div>
  );
}

/**
 * The top of the work item page: what happened to the work item, who or what made the last
 * change, and what a person can do next, with the action on the page when there is one.
 */
export function NextStep({ detail, onChanged }: {
  detail: WorkItemDetail;
  onChanged: () => void;
}) {
  const step = nextStep(detail);
  return (
    <section className="app-section" aria-label="What happened and what comes next">
      <Tile className="app-stack-tight">
        <InlineNotification kind={step.kind} lowContrast hideCloseButton className="app-note"
          title={step.title} subtitle={step.happened} />
        {step.next !== "" && <p className="app-prose">{step.next}</p>}
        {step.link !== undefined && <AppLink to={step.link.to}>{step.link.label}</AppLink>}
        {step.action !== undefined && <ActionButton action={step.action} detail={detail}
          kind="primary" onChanged={onChanged} />}
        {step.alternative !== undefined && <ActionButton action={step.alternative}
          detail={detail} kind="secondary" onChanged={onChanged} />}
        {step.incident === true && <IncidentActions detail={detail} onChanged={onChanged} />}
      </Tile>
    </section>
  );
}
