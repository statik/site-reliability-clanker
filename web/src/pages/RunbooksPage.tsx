import { useState } from "react";
import {
  Button,
  InlineNotification,
  StructuredListBody,
  StructuredListCell,
  StructuredListHead,
  StructuredListRow,
  StructuredListWrapper,
} from "@carbon/react";
import { Stamp, Undo } from "@carbon/icons-react";
import { apiDelete, apiPost, errorMessage } from "@/api/client";
import { runbookPath } from "@/api/urls";
import type { Overview, Runbook, StandingApproval, User } from "@/api/types";
import { ErrorNote, Loaded, PageHeader, ScrollRegion } from "@/components/common";
import { StatusTag, TierTag } from "@/components/status";
import { useApi } from "@/hooks/useApi";
import { formatTime } from "@/lib/time";
import { RunRunbook, STANDING_TIER } from "@/pages/runbooks/RunRunbook";
import { useSession } from "@/state/session";

export interface StandingControl {
  sign: boolean;
  revoke: boolean;
  /** Why a control is off, or "" when nothing is off. */
  reason: string;
}

/**
 * Says whether this user can sign or revoke the standing approval of a runbook, and when
 * not, why. The server checks the same rules.
 */
export function standingControl(user: User | null, runbook: Runbook): StandingControl {
  const signed = runbook.standing_approver !== "";
  if (user?.role !== "admin" && user?.role !== "approver") {
    return { sign: false, revoke: false,
      reason: `Only an approver or an admin signs or revokes a standing approval. You are ` +
        `${user?.display ?? "a user"} (${user?.role ?? "unknown role"}).` };
  }
  if (runbook.tier !== STANDING_TIER) {
    return { sign: false, revoke: signed,
      reason: `This runbook needs tier ${runbook.tier}. A standing approval covers only ` +
        `tier ${STANDING_TIER}.` };
  }
  return { sign: true, revoke: signed, reason: "" };
}

/** Who signed the standing approval of a runbook and when, in one sentence. */
export function signature(runbook: Runbook, users: User[]): string {
  if (runbook.standing_approver === "") {
    return "Nobody signed a standing approval. A run waits for a decision.";
  }
  const signer = users.find((user) => user.name === runbook.standing_approver);
  const name = signer?.display ?? runbook.standing_approver;
  if (runbook.standing_signed_at === "") {
    return `Signed by ${name}.`;
  }
  return `Signed by ${name} on ${formatTime(runbook.standing_signed_at)}.`;
}

function RunbookRow({ runbook, user, users, environments, busy, act }: {
  runbook: Runbook;
  user: User | null;
  users: User[];
  environments: string[] | null;
  busy: boolean;
  act: (runbook: Runbook, action: "sign" | "revoke") => void;
}) {
  const control = standingControl(user, runbook);
  const signed = runbook.standing_approver !== "";
  return (
    <StructuredListRow>
      <StructuredListCell>
        <p>{runbook.title ?? runbook.name}</p>
        <p className="app-mono app-secondary">{runbook.pack}/{runbook.name}</p>
      </StructuredListCell>
      <StructuredListCell noWrap><TierTag tier={runbook.tier} size="sm" /></StructuredListCell>
      <StructuredListCell>{runbook.description}</StructuredListCell>
      <StructuredListCell>
        <StatusTag size="sm" status={signed ? "active" : "not deployed"}
          label={signed ? "Signed" : "Not signed"} />
        <p>{signature(runbook, users)}</p>
        {control.reason !== "" && <p className="app-secondary">{control.reason}</p>}
      </StructuredListCell>
      <StructuredListCell noWrap>
        <div className="app-row">
          <Button size="sm" renderIcon={Stamp} disabled={!control.sign || busy}
            onClick={() => act(runbook, "sign")}>
            {signed ? "Sign again" : "Sign"}
          </Button>
          <Button size="sm" kind="tertiary" renderIcon={Undo} disabled={!control.revoke || busy}
            onClick={() => act(runbook, "revoke")}>
            Revoke
          </Button>
        </div>
      </StructuredListCell>
      <StructuredListCell>
        <RunRunbook runbook={runbook} user={user} environments={environments} />
      </StructuredListCell>
    </StructuredListRow>
  );
}

/**
 * The runbooks with their standing approvals, the controls to sign and to revoke, and a run
 * on one of the deployed environments.
 */
export function RunbookList({ runbooks, user, users, environments, reload }: {
  runbooks: Runbook[];
  user: User | null;
  users: User[];
  /** The deployed environments, or null while they are not loaded. */
  environments: string[] | null;
  reload: () => void;
}) {
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const act = (runbook: Runbook, action: "sign" | "revoke") => {
    const path = `${runbookPath(runbook.pack, runbook.name)}/standing-approval`;
    const ref = `${runbook.pack}/${runbook.name}`;
    setBusy(ref);
    setError(null);
    setDone(null);
    const request = action === "sign" ? apiPost<StandingApproval>(path, {})
      : apiDelete<StandingApproval>(path);
    request.then(
      () => setDone(action === "sign"
        ? `You signed the standing approval of ${ref}.`
        : `You revoked the standing approval of ${ref}.`),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => {
      setBusy(null);
      reload();
    });
  };
  return (
    <div className="app-stack">
      {error !== null && (
        <ErrorNote title="The standing approval did not change." message={error} />
      )}
      {done !== null && (
        <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
          title="Done." subtitle={done} />
      )}
      <ScrollRegion label="Runbooks">
        <StructuredListWrapper aria-label="Runbooks">
          <StructuredListHead>
            <StructuredListRow head>
              <StructuredListCell head>Runbook</StructuredListCell>
              <StructuredListCell head>Tier</StructuredListCell>
              <StructuredListCell head>What it does</StructuredListCell>
              <StructuredListCell head>Standing approval</StructuredListCell>
              <StructuredListCell head>Change</StructuredListCell>
              <StructuredListCell head>Run</StructuredListCell>
            </StructuredListRow>
          </StructuredListHead>
          <StructuredListBody>
            {runbooks.map((runbook) => (
              <RunbookRow key={`${runbook.pack}/${runbook.name}`} runbook={runbook} user={user}
                users={users} environments={environments} busy={busy !== null} act={act} />
            ))}
          </StructuredListBody>
        </StructuredListWrapper>
      </ScrollRegion>
    </div>
  );
}

/** The runbooks of the runbooks repository, who approved their runs, and a run of each. */
export function RunbooksPage() {
  const { user, users } = useSession();
  const runbooks = useApi<Runbook[]>("/runbooks", {
    live: (event) => event.type.startsWith("standing_approval."),
    ignoreAsOf: true,
  });
  const overview = useApi<Overview>("/overview", { ignoreAsOf: true });
  // A run needs the targets of the environment, which the deployment writes.
  const environments = overview.data === null ? null : (overview.data.environments ?? [])
    .filter((env) => env.deployed).map((env) => env.name);
  return (
    <>
      <PageHeader title="Runbooks">
        A runbook is a reviewed job from the runbooks repository. With a standing approval it
        runs at once: an approver or an admin signs it once, and it covers every later run
        until somebody revokes it. Without one, a run waits for the decision of an approver.
        Each run gets its own short-lived grant.
      </PageHeader>
      {overview.error !== null && (
        <ErrorNote title="Could not load the environments, so Run is off."
          message={overview.error} />
      )}
      <Loaded state={runbooks} what="the runbooks">
        {(data) => <RunbookList runbooks={data} user={user} users={users}
          environments={environments}
          reload={runbooks.reload} />}
      </Loaded>
    </>
  );
}
