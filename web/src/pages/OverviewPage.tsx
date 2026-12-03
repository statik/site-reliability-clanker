import { useEffect, useId, useMemo, useState } from "react";
import {
  Button,
  Callout,
  Link,
  StructuredListBody,
  StructuredListCell,
  StructuredListHead,
  StructuredListRow,
  StructuredListWrapper,
  Tag,
  Tile,
} from "@carbon/react";
import { CloudOffline, Launch, TaskComplete, UserAvatar } from "@carbon/icons-react";
import { Link as RouterLink, useNavigate } from "react-router-dom";
import { apiPost, errorMessage } from "@/api/client";
import type { CatchUp, EnvironmentSummary, Overview, Posture, WorkItem } from "@/api/types";
import { AiMark, AppLink, Empty, ErrorNote,
  Loaded, PageHeader, ScrollRegion, Section } from "@/components/common";
import { ReleaseNotice } from "@/components/ReleaseNotice";
import { IconTag, StatusTag, TierTag } from "@/components/status";
import { anyEvent, useApi } from "@/hooks/useApi";
import { counted, waitingText } from "@/lib/count";
import { formatTime, shortHash } from "@/lib/time";
import { ComponentsPanel } from "@/pages/overview/ComponentsPanel";
import { HealthChart } from "@/pages/overview/HealthChart";
import { useSession } from "@/state/session";

const COMPONENT_LABEL: Record<string, string> = {
  kubernetes: "Kubernetes",
  node_image: "Node image",
  postgres: "Postgres",
  paperboat: "Paperboat",
};

function Count({ label, value, to }: { label: string; value: number; to?: string }) {
  return (
    <div>
      <p className="app-big">{value}</p>
      <p className="app-label">{to === undefined ? label : <AppLink to={to}>{label}</AppLink>}</p>
    </div>
  );
}

/**
 * The catch-up of this visit. Its counts stay as they were when the visit started, except the
 * count of decisions that wait: that count is live, and it links to Approvals.
 */
export function CatchUpPanel({ catchUp, waiting }: { catchUp: CatchUp; waiting: number }) {
  return (
    <Tile className="app-stack" decorator={
      <AiMark source="template" what="catch-up narrative" />
    }>
      <p className="app-label">Since your last visit, {formatTime(catchUp.since)}</p>
      <p className="app-prose">{catchUp.narrative}</p>
      <div className="app-row app-spread">
        <Count label="Decisions waiting" value={waiting} to="/approvals" />
        <Count label="Changes applied" value={catchUp.applied} />
        <Count label="Failed" value={catchUp.failed} />
        <Count label="Rolled back" value={catchUp.rolled_back} />
        <Count label="Incidents" value={catchUp.incidents} />
      </div>
      <p className="app-label">Source of the narrative: {catchUp.narrative_source}.</p>
    </Tile>
  );
}

function healthOf(env: EnvironmentSummary) {
  if (!env.deployed) {
    return <StatusTag status="not deployed" />;
  }
  const health = env.health;
  if (health === null || health.total === 0) {
    return <StatusTag status="open" label="No health sample yet" />;
  }
  const rate = (health.ok / health.total) * 100;
  return (
    <StatusTag status={rate >= 99 ? "ok" : rate >= 90 ? "degraded" : "failed"}
      label={`${rate.toFixed(1)}% success, p95 ${Math.round(health.p95_ms)} ms`} />
  );
}

/**
 * Offers the first deployment of an environment that has none, unless an open work item
 * changes its layers: the server says so in `start_blocker`. The server starts a
 * blank-slate work item, which plans and then waits for approval.
 */
export function StartDeployment({ env }: { env: EnvironmentSummary }) {
  const { user, asOf } = useSession();
  const navigate = useNavigate();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  if (env.start_blocker !== "") {
    return null;
  }
  const refusal = asOf !== null ? "You are viewing a past time."
    : user !== null && user.role !== "admin"
      ? `You have the role ${user.role}. Only an admin can start a deployment.` : "";
  const start = () => {
    setBusy(true);
    setError(null);
    apiPost<WorkItem>(`/environments/${encodeURIComponent(env.name)}/blank-slate`, {}).then(
      (created) => navigate(`/work/${encodeURIComponent(created.id)}`),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  return (
    <div className="app-stack-tight">
      <p className="app-secondary">
        Nothing is deployed and no open work item changes the layers. A deployment plans
        every layer and then waits for approval.
      </p>
      <div className="app-row">
        <Button kind="primary" size="md" disabled={busy || refusal !== ""} onClick={start}>
          Start a deployment
        </Button>
        {refusal !== "" && <span className="app-secondary">{refusal}</span>}
      </div>
      {error !== null && <ErrorNote title="The deployment did not start." message={error} />}
    </div>
  );
}

export function EnvironmentTile({ env }: { env: EnvironmentSummary }) {
  const layers = Object.values(env.layers);
  return (
    <Tile className="app-stack-tight">
      <div className="app-row app-spread">
        <h3 className="app-heading">{env.name}</h3>
        <Tag type="outline" size="sm">{env.cloud}</Tag>
      </div>
      {healthOf(env)}
      <p className="app-label">
        {layers.filter(Boolean).length} of {layers.length} layers applied · state as of{" "}
        {formatTime(env.snapshot_ts)}
      </p>
      <div className="app-row">
        {Object.entries(env.versions).map(([component, version]) => (
          <Tag key={component} type="gray" size="sm">
            {COMPONENT_LABEL[component] ?? component} {version === "" ? "–" : version}
          </Tag>
        ))}
      </div>
      <div className="app-row app-spread">
        <AppLink to="/activity">{counted(env.open_work_items, "open work item")}</AppLink>
        {env.app_url !== "" && (
          <Link href={env.app_url} target="_blank" rel="noreferrer" renderIcon={Launch}>
            Open the application
          </Link>
        )}
      </div>
      <StartDeployment env={env} />
    </Tile>
  );
}

function PlannedCloud({ cloud }: { cloud: string }) {
  return (
    <Tile className="app-stack-tight">
      <div className="app-row app-spread">
        <h3 className="app-heading">{cloud}</h3>
        <IconTag type="outline" icon={CloudOffline}>Validated, not applied</IconTag>
      </div>
      <p className="app-secondary">
        The platform code for this cloud passes validation. Nothing is created in a cloud
        account until the owner approves the cost.
      </p>
    </Tile>
  );
}

/** Reports whether the signed-in person can decide. Before the users load, it says yes. */
function useDecides(): boolean {
  const { user } = useSession();
  return user?.role !== "viewer";
}

/**
 * The notice at the top of the Overview while work items wait for a decision. It opens the
 * work item when there is one, and Approvals when there are more.
 */
export function WaitingNotice({ waiting }: { waiting: WorkItem[] }) {
  const decides = useDecides();
  const titleId = useId();
  const first = waiting[0];
  if (first === undefined) {
    return null;
  }
  const one = waiting.length === 1;
  const action = decides ? "Review and decide" : "Review";
  return (
    <Callout kind="info" lowContrast className="app-note" titleId={titleId}
      title={`${waitingText(waiting.length)}.`}
      subtitle={one ? `${first.id}: ${first.title}.`
        : `${waiting.map((item) => item.id).join(", ")}.`}>
      <div className="app-notice-action">
        <Link as={RouterLink} to={one ? `/work/${first.id}` : "/approvals"}
          aria-describedby={titleId}>
          {one ? action : "Open Approvals"}
        </Link>
      </div>
    </Callout>
  );
}

/** Says for whom a work item that waits for a decision waits. */
function waitsFor(item: WorkItem, decides: boolean): string {
  if (item.state === "NeedsHuman") {
    return decides ? "This incident needs your decision" : "This incident waits for an approver";
  }
  // The person who asked for a run may not be the one who approves it.
  if (item.kind.startsWith("runbook:")) {
    return decides ? "This run waits for a decision" : "This run waits for an approver";
  }
  return decides ? "Waits for your decision" : "Waits for an approver";
}

/**
 * The work items that wait for a decision, each with the action that opens it: changes that
 * wait for approval, and incidents that need a human.
 */
export function NeedsYou({ waiting }: { waiting: WorkItem[] }) {
  const decides = useDecides();
  if (waiting.length === 0) {
    return <Empty icon={<TaskComplete size={32} />}>Nothing waits for a decision.</Empty>;
  }
  return (
    <div className="app-stack-tight">
      {waiting.map((item) => (
        <Tile key={item.id} className="app-stack-tight">
          <div className="app-row">
            {item.tier === "" ? <Tag type="outline" size="sm">{item.kind}</Tag>
              : <TierTag tier={item.tier} size="sm" />}
            <Tag type="outline" size="sm">{item.env}</Tag>
            <strong>{item.id} · {item.title}</strong>
          </div>
          <p>{item.explanation.sentence || item.summary}</p>
          <div className="app-row app-spread">
            <IconTag type="purple" icon={UserAvatar} size="sm">{waitsFor(item, decides)}</IconTag>
            <Button kind="primary" size="sm" as={RouterLink} to={`/work/${item.id}`}>
              {decides ? "Review and decide" : "Review"}
            </Button>
          </div>
        </Tile>
      ))}
    </div>
  );
}

function PostureMatrix({ posture }: { posture: Posture }) {
  return (
    <ScrollRegion label="Version posture">
      <StructuredListWrapper aria-label="Version posture">
        <StructuredListHead>
          <StructuredListRow head>
            <StructuredListCell head>Environment</StructuredListCell>
            {posture.components.map((component) => (
              <StructuredListCell head key={component}>
                {COMPONENT_LABEL[component] ?? component}
              </StructuredListCell>
            ))}
          </StructuredListRow>
        </StructuredListHead>
        <StructuredListBody>
          {posture.rows.map((row) => (
            <StructuredListRow key={row.env}>
              <StructuredListCell noWrap>{row.env}</StructuredListCell>
              {posture.components.map((component) => {
                const cell = row.cells[component];
                if (cell === undefined) {
                  return <StructuredListCell key={component}>–</StructuredListCell>;
                }
                const behind = cell.status === "behind"
                  ? `Behind: ${cell.current}, latest ${cell.latest}` : undefined;
                return (
                  <StructuredListCell key={component}>
                    <StatusTag status={cell.status} size="sm"
                      {...(behind === undefined ? {} : { label: behind })} />
                    {cell.status === "current" && <span> {cell.current}</span>}
                  </StructuredListCell>
                );
              })}
            </StructuredListRow>
          ))}
        </StructuredListBody>
      </StructuredListWrapper>
    </ScrollRegion>
  );
}

const SEEN_DELAY_MS = 5000;

/**
 * Records the visit, so that the catch-up of the next visit starts here. It waits until the
 * panel has been on screen, and it never runs for a past time.
 */
function useMarkSeen(): string | null {
  const { asOf } = useSession();
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    if (asOf !== null) {
      return;
    }
    const timer = window.setTimeout(() => {
      apiPost("/me/seen", {}).then(() => setError(null),
        (failure: unknown) => setError(errorMessage(failure)));
    }, SEEN_DELAY_MS);
    return () => window.clearTimeout(timer);
  }, [asOf]);
  return error;
}

function Body({ overview }: { overview: Overview }) {
  const posture = useApi<Posture>("/posture", { live: anyEvent });
  const now = useMemo(() => new Date(overview.now), [overview.now]);
  const chain = overview.chain;
  // The catch-up of this visit stays on screen after the visit is recorded.
  const [catchUp] = useState(overview.catch_up);
  const seenError = useMarkSeen();
  const deployed = useMemo(() => overview.environments.filter((env) => env.deployed)
    .map((env) => env.name), [overview.environments]);
  return (
    <div className="app-stack">
      <WaitingNotice waiting={overview.waiting} />
      <Section title="Catch-up">
        <CatchUpPanel catchUp={catchUp} waiting={overview.waiting.length} />
      </Section>
      {seenError !== null && (
        <ErrorNote title="Could not record this visit." message={seenError} />
      )}
      <div className="app-two-col">
        <Section title="Needs you"><NeedsYou waiting={overview.waiting} /></Section>
        <Section title="Audit chain">
          <Tile className="app-stack-tight">
            <StatusTag status={chain.ok ? "ok" : "failed"}
              label={chain.ok ? "Chain verified" : "Chain broken"} />
            <p>{chain.count} events. Head {shortHash(chain.head_hash, 16)}</p>
            {!chain.ok && <p>Broken at event {chain.broken_seq}: {chain.reason}</p>}
            <AppLink to="/audit">Open the audit log</AppLink>
          </Tile>
        </Section>
      </div>
      <Section title="Environments">
        <div className="app-grid">
          {overview.environments.map((env) => <EnvironmentTile key={env.name} env={env} />)}
          {overview.planned_clouds.map((cloud) => <PlannedCloud key={cloud} cloud={cloud} />)}
        </div>
      </Section>
      <ComponentsPanel envs={deployed} />
      <Section title="Version posture">
        <Loaded state={posture} what="the version posture">
          {(data) => <PostureMatrix posture={data} />}
        </Loaded>
      </Section>
      <Section title="Success rate, last 14 days"><HealthChart now={now} /></Section>
      <p className="app-label">
        Server time {formatTime(overview.now)} · agent mode {overview.agent_mode}
      </p>
    </div>
  );
}

/** Is each environment healthy, what needs me now, and what happened since I last looked? */
export function OverviewPage() {
  const overview = useApi<Overview>("/overview", { live: anyEvent });
  return (
    <>
      <PageHeader title="Overview" />
      <ReleaseNotice />
      <Loaded state={overview} what="the overview">
        {(data) => <Body overview={data} />}
      </Loaded>
    </>
  );
}
