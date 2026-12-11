import { useState } from "react";
import { Button, InlineNotification, Tag, Tile } from "@carbon/react";
import { PlayFilledAlt, StopFilledAlt } from "@carbon/icons-react";
import { apiPost, errorMessage } from "@/api/client";
import type { ApprovalSettings, LocalInference, ModelSettings, User, VersionInfo }
  from "@/api/types";
import { ErrorNote, Loaded, PageHeader, Section } from "@/components/common";
import { ReleaseNoticeView } from "@/components/ReleaseNotice";
import { SimpleTable } from "@/components/SimpleTable";
import type { Column } from "@/components/SimpleTable";
import { StatusTag } from "@/components/status";
import { useApi } from "@/hooks/useApi";
import { SlackSection } from "@/pages/slack/SlackSection";
import { TokensSection } from "@/pages/TokensSection";
import { useSession } from "@/state/session";

const MODE_MEANING: Record<string, string> = {
  openrouter: "Each role calls its model through OpenRouter, with the key of this control plane.",
  local: "Each role calls a model on an endpoint that the operator runs, and no prompt goes " +
    "to a hosted provider.",
  replay: "Answers are recorded, and no model is called.",
  bedrock: "Each role calls an inference profile of Amazon Bedrock in the AWS account of " +
    "this control plane. Bedrock bills each token.",
  vertex: "Each role calls a Gemini model on Vertex AI in the Google Cloud project of this " +
    "control plane. Google bills each token to that project.",
};

interface RoleModel {
  role: string;
  model: string;
}

const MODEL_COLUMNS: Column<RoleModel>[] = [
  { key: "role", header: "Role", value: (row) => row.role },
  { key: "model", header: "Model", value: (row) => row.model },
];

/**
 * Says whether this user can start and stop the local inference, and when not, why. The
 * server checks the same rule.
 */
export function localControl(user: User | null, local: LocalInference):
{ allowed: boolean; reason: string } {
  if (!local.available) {
    return { allowed: false, reason: local.reason ?? "This control plane cannot control it." };
  }
  if (user?.role !== "admin" && user?.role !== "approver") {
    return { allowed: false,
      reason: `Only an admin or an approver starts or stops the local inference. You are ` +
        `${user?.display ?? "a user"} (${user?.role ?? "unknown role"}).` };
  }
  return { allowed: true, reason: "" };
}

function modelState(local: LocalInference): string {
  if (!local.running) {
    return `The server does not answer at ${local.url ?? "its address"}.`;
  }
  if (local.model_loaded) {
    return `The model ${local.model ?? ""} is in memory.`;
  }
  if (local.model_present) {
    return `The server holds the model ${local.model ?? ""}. It is not in memory.`;
  }
  return `The server does not hold the model ${local.model ?? ""}.`;
}

function LocalTile({ local, user, reload }: {
  local: LocalInference;
  user: User | null;
  reload: () => void;
}) {
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const control = localControl(user, local);
  const run = (action: "start" | "stop") => {
    setBusy(action);
    setError(null);
    setDone(null);
    apiPost<ModelSettings>(`/settings/model/local/${action}`, {}).then(
      (answer) => setDone(answer.done ?? ""),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => {
      setBusy(null);
      reload();
    });
  };
  return (
    <Tile className="app-stack-tight">
      <div className="app-row app-spread">
        <h3 className="app-heading">Local inference</h3>
        {local.available && (
          <StatusTag status={local.running ? "running" : "not deployed"} size="sm"
            label={local.running ? `Ollama ${local.version ?? ""} runs` : "Not running"} />
        )}
      </div>
      {local.available && (
        <p>
          {modelState(local)}
          {local.started_by_src && " S.R.C. started the server, and Stop stops it."}
          {local.running && !local.started_by_src &&
            " S.R.C. did not start the server, so Stop unloads the model and leaves the server."}
        </p>
      )}
      {!control.allowed && <p className="app-secondary">{control.reason}</p>}
      {error !== null && (
        <ErrorNote title="The local inference did not change." message={error} />
      )}
      {done !== null && (
        <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
          title="Done." subtitle={done} />
      )}
      <div className="app-row">
        <Button size="sm" renderIcon={PlayFilledAlt} disabled={!control.allowed || busy !== null}
          onClick={() => run("start")}>
          {busy === "start" ? "Starting" : "Start"}
        </Button>
        <Button size="sm" kind="tertiary" renderIcon={StopFilledAlt}
          disabled={!control.allowed || busy !== null} onClick={() => run("stop")}>
          {busy === "stop" ? "Stopping" : "Stop"}
        </Button>
      </div>
    </Tile>
  );
}

function keyText(data: ModelSettings): string {
  if (data.mode === "bedrock") {
    return "No key. The AWS credentials of the control plane sign each call: on AWS, the " +
      "role of its instance.";
  }
  if (data.mode === "vertex") {
    return "No key. The service account of the instance gets a short-lived access token for " +
      "each call.";
  }
  return data.key_set ? "A key is set. The dashboard never shows it." : "No key is set.";
}

/** The section "Language model": what answers, and the control of the local inference. */
export function ModelSection({ data, user, reload }: {
  data: ModelSettings;
  user: User | null;
  reload: () => void;
}) {
  const models = Object.entries(data.models ?? {})
    .map(([role, model]) => ({ role, model }))
    .toSorted((a, b) => a.role.localeCompare(b.role));
  return (
    <Section title="Language model">
      <div className="app-grid">
        <Tile className="app-stack-tight">
          <div className="app-row app-spread">
            <h3 className="app-heading">{data.provider}</h3>
            <Tag type="blue" size="sm">Mode: {data.mode}</Tag>
          </div>
          <p>{MODE_MEANING[data.mode] ?? "The dashboard does not know this mode."}</p>
          {data.base_url !== undefined && data.base_url !== "" && (
            <p>
              <span className="app-label">Endpoint</span>{" "}
              <span className="app-mono">{data.base_url}</span>
            </p>
          )}
          {data.region !== undefined && data.region !== "" && (
            <p>
              <span className="app-label">Region</span>{" "}
              <span className="app-mono">{data.region}</span>
            </p>
          )}
          {data.project !== undefined && data.project !== "" && (
            <p>
              <span className="app-label">Project</span>{" "}
              <span className="app-mono">{data.project}</span>
            </p>
          )}
          <p>
            <span className="app-label">Key</span>{" "}
            {keyText(data)}
          </p>
          <p className="app-secondary">
            This page does not change the provider. To change it, run the setup wizard
            again: <span className="app-mono">clanker setup</span>
          </p>
        </Tile>
        <LocalTile local={data.local} user={user} reload={reload} />
      </div>
      <SimpleTable title="Model of each role" rows={models} rowId={(row) => row.role}
        columns={MODEL_COLUMNS} size="sm" empty="No model is called in this mode." />
    </Section>
  );
}

/** Names a list of tiers in words, such as "T1, T2 and T3". */
export function tierList(tiers: string[]): string {
  if (tiers.length < 2) {
    return tiers.join("");
  }
  return `${tiers.slice(0, -1).join(", ")} and ${tiers.at(-1) ?? ""}`;
}

/** The section "Approvals": who approves a change, and what an AI client may approve. */
export function ApprovalSection({ data }: { data: ApprovalSettings }) {
  const tiers = data.mcp_approve_tiers;
  return (
    <Section title="Approvals">
      <Tile className="app-stack-tight">
        <p>
          <span className="app-label">Tier T3</span>{" "}
          {data.t3_approvers === 1
            ? "One approver. One person approves alone, also a change that this person " +
              "asked for or proposed."
            : `${data.t3_approvers} different approvers. The person who asked for a run or ` +
              "proposed a change does not count."}
        </p>
        <p>
          <span className="app-label">Through MCP</span>{" "}
          {tiers.length === 0
            ? "No approval. An AI client rejects or requests changes; a person approves here."
            : `A person may approve tier ${tierList(tiers)} through an AI client. The ` +
              "approval counts as the person of the token, with the rules above. It is " +
              "refused for a work item that the same person asked for through MCP."}
        </p>
        <p className="app-secondary">
          The control plane reads these settings from{" "}
          <span className="app-mono">{data.file}</span> in the repository{" "}
          <span className="app-mono">{data.repository}</span>.
        </p>
      </Tile>
    </Section>
  );
}

/** The section "Version": the release that the control plane runs, and a newer one. */
export function VersionSection({ info, user }: { info: VersionInfo; user: User | null }) {
  return (
    <Section title="Version">
      <ReleaseNoticeView info={info} user={user} />
      <p>
        The control plane runs S.R.C. <span className="app-mono">{info.version}</span>.
      </p>
    </Section>
  );
}

/** The settings of the control plane that a person can see and change from the dashboard. */
export function SettingsPage() {
  const { user, signIn } = useSession();
  const settings = useApi<ModelSettings>("/settings/model", {
    live: (event) => event.type.startsWith("model."),
    pollMs: 10_000,
    ignoreAsOf: true,
  });
  const version = useApi<VersionInfo>("/version", { ignoreAsOf: true });
  const approvals = useApi<ApprovalSettings>("/settings/approvals", { ignoreAsOf: true });
  return (
    <>
      <PageHeader title="Settings">
        What this control plane uses to write and to explain, the model server on this
        machine, who approves a change, the Slack app, your tokens for git, scripts and AI
        clients, and the version of S.R.C.
      </PageHeader>
      <Loaded state={settings} what="the settings">
        {(data) => <ModelSection data={data} user={user} reload={settings.reload} />}
      </Loaded>
      <Loaded state={approvals} what="the approval settings">
        {(data) => <ApprovalSection data={data} />}
      </Loaded>
      {signIn && <SlackSection user={user} />}
      {signIn && <TokensSection user={user} />}
      <Loaded state={version} what="the version">
        {(data) => <VersionSection info={data} user={user} />}
      </Loaded>
    </>
  );
}
