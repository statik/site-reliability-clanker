import { useState } from "react";
import { Button, Select, SelectItem } from "@carbon/react";
import { useNavigate } from "react-router-dom";
import { apiPost, errorMessage } from "@/api/client";
import { runbookPath } from "@/api/urls";
import type { Runbook, User, WorkItem } from "@/api/types";
import { ErrorNote } from "@/components/common";

/** The only tier that a standing approval covers, as runbook.StandingTier on the server. */
export const STANDING_TIER = "T1";

/** Reports whether a standing approval covers a run of the runbook, so that it runs at once. */
export function runsAtOnce(runbook: Runbook): boolean {
  return runbook.tier === STANDING_TIER && runbook.standing_approver !== "";
}

/**
 * Says why this person cannot start a run of a runbook, or "" when the person can. The
 * server checks the same role.
 *
 * @param environments The deployed environments, or null while they are not loaded.
 */
export function runRefusal(user: User | null, environments: string[] | null): string {
  if (user?.role !== "admin" && user?.role !== "approver") {
    return `Only an approver or an admin starts a run. You are ${user?.display ?? "a user"} ` +
      `(${user?.role ?? "unknown role"}).`;
  }
  if (environments === null) {
    return "The environments are not loaded yet.";
  }
  return environments.length === 0 ? "No environment is deployed, so nothing can run yet." : "";
}

/** Each input of the runbook with the value that the person chose, or its first value. */
function chosenParams(runbook: Runbook, chosen: Record<string, string>): Record<string, string> {
  const params: Record<string, string> = {};
  for (const [name, field] of Object.entries(runbook.inputs ?? {})) {
    params[name] = chosen[name] ?? field.values?.[0] ?? "";
  }
  return params;
}

/**
 * Starts a run of one runbook on a deployed environment, with a value for each input. Under a
 * standing approval it runs at once; otherwise it waits for the decision of an approver. Either
 * way the page of the new work item opens.
 */
export function RunRunbook({ runbook, user, environments }: {
  runbook: Runbook;
  user: User | null;
  /** The deployed environments, or null while they are not loaded. */
  environments: string[] | null;
}) {
  const navigate = useNavigate();
  const [picked, setPicked] = useState("");
  const [chosen, setChosen] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const deployed = environments ?? [];
  const env = deployed.includes(picked) ? picked : deployed[0] ?? "";
  const params = chosenParams(runbook, chosen);
  const refusal = runRefusal(user, environments);
  const id = `run-${runbook.pack}-${runbook.name}`;
  const run = () => {
    setBusy(true);
    setError(null);
    apiPost<WorkItem>(runbookPath(runbook.pack, runbook.name), { env, params }).then(
      (created) => navigate(`/work/${encodeURIComponent(created.id)}`),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  return (
    <div className="app-stack-tight">
      {deployed.length > 1 && (
        <Select id={`${id}-env`} labelText="Environment" size="sm" value={env}
          disabled={refusal !== ""} onChange={(event) => setPicked(event.target.value)}>
          {deployed.map((name) => <SelectItem key={name} value={name} text={name} />)}
        </Select>
      )}
      {Object.entries(runbook.inputs ?? {}).map(([input, field]) => (
        <Select key={input} id={`${id}-${input}`} labelText={input} size="sm"
          value={params[input] ?? ""} disabled={refusal !== ""}
          onChange={(event) => setChosen({ ...chosen, [input]: event.target.value })}>
          {(field.values ?? []).map((value) => (
            <SelectItem key={value} value={value} text={value} />
          ))}
        </Select>
      ))}
      <div className="app-row">
        <Button size="sm" kind="secondary" disabled={busy || refusal !== ""} onClick={run}>
          Run
        </Button>
      </div>
      <p className="app-secondary">
        {refusal !== "" ? refusal : runsAtOnce(runbook)
          ? `Runs at once on ${env} under the standing approval.`
          : `Waits on ${env} for a decision on its page, which says who may approve it.`}
      </p>
      {error !== null && <ErrorNote title="The run did not start." message={error} />}
    </div>
  );
}
