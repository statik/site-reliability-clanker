export type Role = "viewer" | "approver" | "admin";

export interface User {
  name: string;
  display: string;
  role: Role;
  email: string;
  last_seen: string;
  /** The person gave the name; no identity provider confirmed it. */
  self_declared: boolean;
}

export interface Explanation {
  sentence: string;
  why: string;
  downtime: string;
  user_effect: string;
  cost_change: string;
  duration: string;
  pre_checks: string[] | null;
  backup: string;
  rollback: string;
  verification: string;
  if_deferred: string;
  source: string;
}

export interface WorkItem {
  id: string;
  title: string;
  kind: string;
  env: string;
  layers: string[] | null;
  state: string;
  tier: string;
  tier_rule: string;
  trigger: string;
  pr_id: number;
  commit: string;
  base_commit: string;
  summary: string;
  explanation: Explanation;
  scheduled_for: string;
  /** The start of the maintenance window that a scheduled work item waits for, or "". */
  maintenance_window: string;
  rollback_of: string;
  /** The work item that this one runs again, or "". */
  retry_of: string;
  created_at: string;
  updated_at: string;
}

/** The last change of state of a work item. For a failed work item, `by` failed it. */
export interface Outcome {
  state: string;
  from: string;
  by: string;
  reason: string;
  at: string;
}

/** The work items that follow a work item. Each is "" when there is none. */
export interface WorkItemLinks {
  retried_by: string;
  rolled_back_by: string;
  /**
   * The later work item that superseded this one, or "": a work item whose verification
   * covers this failed one, or the update of a newer release of the platform code.
   */
  superseded_by: string;
}

/**
 * Whether a person can take an action on a work item now, such as Run again or Verify again,
 * and the roles that may take it.
 */
export interface ActionCheck {
  possible: boolean;
  /** Why the action is not possible now. */
  reason?: string;
  /** The work item that blocks it: open work, the one that runs it again, or later work. */
  blocker?: string;
  roles: Role[];
}

/**
 * What a plan does to one resource: the names of planfacts.Action in the core. The core
 * leaves out a read of a data source and a resource that does not change. OpenTofu's
 * ["delete"] is "destroy", and both orders of a replacement are "replace".
 */
export type PlanAction = "create" | "update" | "replace" | "destroy";

export interface ResourceChange {
  address: string;
  type: string;
  name: string;
  action: PlanAction;
  details: string[] | null;
}

export interface PlanFacts {
  add: number;
  change: number;
  destroy: number;
  replace: number;
  resources: ResourceChange[] | null;
  outputs: string[] | null;
  /** Set only when the core warns the approver, for example of a version that goes down
   *  across a release that changed the database schema. */
  warnings?: string[];
}

/** One finding of the plan guard: a part of the plan that reaches outside its environment. */
export interface PolicyRefusal {
  rule: string;
  address: string;
  text: string;
}

export interface PolicyDecision {
  tier: string;
  rule: string;
  reasons: string[] | null;
  create_only: boolean;
  /** Set only when the plan guard refused the plan. No approval covers such a plan. */
  refusals?: PolicyRefusal[];
}

/** One call of the apply of a plan that the IAM simulator refuses. */
export interface PermissionRefusal {
  action: string;
  resource: string;
  by: string;
  text: string;
}

/** What the IAM simulator says about the calls of the apply of a plan, for the applier role
 *  of its layer. It never blocks an approval. */
export interface Rehearsal {
  role: string;
  calls: number;
  refusals?: PermissionRefusal[];
  /** The AWS resource types of the plan that the permission table has no entry for. */
  unchecked?: string[];
  /** The actions whose ARN the permission table only guesses, so a pass is not a proof. */
  guessed?: string[];
  /** Why the rehearsal did not run, or did not finish. */
  error?: string;
}

export interface Plan {
  id: number;
  work_item: string;
  layer: string;
  commit: string;
  plan_sha256: string;
  facts: PlanFacts;
  policy: PolicyDecision;
  /** Set only for a plan on AWS that the core rehearsed. */
  rehearsal?: Rehearsal;
  superseded: boolean;
  created_at: string;
}

export interface Approval {
  id: number;
  work_item: string;
  approver: string;
  decision: string;
  comment: string;
  commit: string;
  plan_hashes: Record<string, string> | null;
  at: string;
}

export interface Job {
  id: number;
  work_item: string;
  layer: string;
  kind: string;
  status: string;
  grant_id: string;
  tool_digest: string;
  started_at: string;
  ended_at: string;
}

export interface AuditEvent {
  seq: number;
  ts: string;
  wall_ts: string;
  type: string;
  actor: string;
  env?: string;
  layer?: string;
  work_item?: string;
  summary: string;
  data: Record<string, unknown> | null;
  prev_hash: string;
  hash: string;
}

export interface Grant {
  id: string;
  work_item: string;
  env: string;
  layer: string;
  identity: string;
  kind: string;
  commit: string;
  plan_sha256: string;
  tier: string;
  approvers: string[] | null;
  not_before: string;
  expires: string;
  signature: string;
  status: string;
  issued_at: string;
  ended_at: string;
}

export interface PullRequest {
  id: number;
  repo: string;
  title: string;
  body: string;
  branch: string;
  base: string;
  head_commit: string;
  base_commit: string;
  state: string;
  author: string;
  work_item: string;
  created_at: string;
  merged_at: string;
}

/** One resource block that the configuration of a layer declares. */
export interface PreviewResource {
  /** The address with the module calls that lead to it and without instance keys. */
  address: string;
  type: string;
  /** How many instances count or for_each makes, or what the number depends on. */
  note?: string;
  /** What AWS bills for all instances of the block, such as "2 × t4g.medium". Set only
   *  with a price. */
  size?: string;
  /** The estimated price of one week. Set only when the core has a price. */
  weekly_usd?: number;
}

/** What the configuration of a layer that is planned at apply time declares. The core
 *  reads it from the configuration; it is not a plan. */
export interface LayerPreview {
  layer: string;
  resources: PreviewResource[] | null;
  /** The sum of the priced resources. A resource without a price is not in it. */
  weekly_usd: number;
  /** The region and the date of the list prices of the estimate. */
  price_region: string;
  prices_checked: string;
  /** Set when the core could not read the configuration. */
  error?: string;
  /** What the IAM simulator says about the calls of the apply of the layer, as if the core
   *  creates each resource. Set only on AWS. */
  rehearsal?: Rehearsal;
}

export interface WorkItemDetail {
  work_item: WorkItem;
  plans: Plan[] | null;
  approvals: Approval[] | null;
  jobs: Job[] | null;
  events: AuditEvent[] | null;
  approvers_required: number;
  /** The approvers whose approval covers the current commit and plans. */
  valid_approvers: string[] | null;
  outcome: Outcome;
  links: WorkItemLinks;
  run_again: ActionCheck;
  /** Whether the work item can be verified again, after it failed in its verification. */
  verify_again: ActionCheck;
  /** Only for an incident: whether a person can act on it now, and the routine runbooks. */
  incident?: IncidentOffer;
  /**
   * Only for a run of a runbook: the person who asked for it, and whether that person may
   * approve it, which only the settings of one person who approves alone allow.
   */
  requester?: { name: string; may_approve: boolean };
  /**
   * Only for a change that a person proposed with a push: that person, and whether that
   * person may approve it. At tier T3 only the settings of one person who approves alone
   * allow it.
   */
  author?: { name: string; may_approve: boolean };
  deferred_layers: string[] | null;
  /** What the configuration of each layer in deferred_layers declares. */
  layer_previews: LayerPreview[] | null;
  pull?: PullRequest;
  diff?: string;
  grants: Grant[] | null;
  /** Only for a drift check: its drift report and the approvers of each delegation. */
  drift?: DriftDetail;
}

/** One line of a drift report (docs/PLAN.md section 5.8). */
export interface DriftDifference {
  id: string;
  layer: string;
  address?: string;
  kind?: string;
  namespace?: string;
  name?: string;
  /** "label", "annotation", "secret", "attribute", "object" or "output". */
  field: string;
  key?: string;
  /** The value in the environment and in the code; an annotation of an object that is not a
   * namespace has none. */
  environment?: string;
  code?: string;
  detail?: string;
  /** The field managers of Kubernetes that wrote the field, without OpenTofu. */
  changed_by?: string[];
  owner?: string;
  reason?: string;
  /** The work item that added the delegation of a delegated line. */
  work_item?: string;
  keepable?: boolean;
}

export interface DriftReport {
  env: string;
  work_item: string;
  commit: string;
  unexpected: DriftDifference[];
  delegated: DriftDifference[];
  notes?: string[];
}

export interface DriftDetail {
  report: DriftReport;
  /** The approvers of each delegation, by the work item that added it. */
  approvers: Record<string, string[]>;
  keepable: boolean;
}

export interface HealthSample {
  ts: string;
  env: string;
  /** The name of the pack of the sample. */
  app: string;
  ok: number;
  total: number;
  p95_ms: number;
  version: string;
}

/** An application pack of the catalog, as `GET /packs` offers it to one environment. */
export interface CatalogPack {
  name: string;
  title: string;
  description: string;
  /** The version of the pack. */
  version: string;
  /** The release of the application that an addition installs. */
  first_release: string;
  origin: string;
  /** What the platform makes for the pack, and the values that a person gives, each a
   *  sentence. */
  needs: string[];
  installed: boolean;
  /** Why the pack cannot be added now. Absent or "" when it can, and for an installed pack. */
  blocked?: string;
  /** The inputs of the licence of a host pack, which a person gives with the addition or
   *  later with "Give a licence". Empty for another pack. */
  licence_inputs: PackLicenceInput[];
}

/** An input of the licence of a host pack that a person gives: a file or a key. */
export interface PackLicenceInput {
  key: string;
  title: string;
  /** "file" for a licence file, "text" for a licence key. */
  kind: string;
}

/** The licence of a host pack (docs/PACKS.md E.12). */
export interface PackLicence {
  /** No licence that a person gave is on the host yet. */
  needed: boolean;
  /** The keys of the inputs that a person gave, never a value. */
  given: string[];
  given_at?: string;
  given_by?: string;
  /** The lines of the status of the licence manager that the newest step on the host
   *  printed, with key lines hidden. */
  status: string[];
  status_at?: string;
  status_work_item?: string;
  inputs: PackLicenceInput[];
}

/** The answer of `POST /environments/{env}/packs/{name}/inputs`. */
export interface GivenInputs {
  pack: string;
  given: string[];
  /** The work item that brings the inputs to the host, or null: the note says when. */
  work_item: WorkItem | null;
  note: string;
}

/** The answer of `GET /packs`: the catalog for one environment. */
export interface PackCatalog {
  env: string;
  packs: CatalogPack[];
}

/** An installed pack of an environment, as `GET /environments/{env}/packs` lists it. */
/** A generated input of a pack, without its value. */
export interface PackCredentialName {
  key: string;
  title: string;
}

/**
 * A generated input of a pack with its value, which only an admin reads. `user` is the user
 * that the value signed in as, when the core checks the value before it shows it.
 */
export interface PackCredential extends PackCredentialName {
  value: string;
  user?: string;
}

export interface InstalledPack {
  env: string;
  name: string;
  /** The place of the pack in the order of installation, from 1. */
  position: number;
  version: string;
  sha256: string;
  origin: string;
  /** The core gave the pack a host name of its own. */
  hostname: boolean;
  /** The work item that added the pack. */
  work_item: string;
  added_at: string;
  title: string;
  /** The address of the application, or "" before the layer applied the pack. */
  url: string;
  /** The version of the application that the layer declares. */
  release: string;
  /** The newest health sample of the pack, or null. */
  health: HealthSample | null;
  routes_by_host: boolean;
  /** The generated inputs of the pack, such as the password of its first administrator,
   * without their values. An admin reads a value with packCredentialsPath. */
  credentials: PackCredentialName[];
  /** The description of the pack, which can name where a person gets its licence. */
  description: string;
  /** The licence of a host pack whose inputs are a licence, or null. */
  licence: PackLicence | null;
}

export interface EnvironmentSummary {
  name: string;
  cloud: string;
  layers: Record<string, boolean>;
  versions: Record<string, string>;
  health: HealthSample | null;
  app_url: string;
  open_work_items: number;
  deployed: boolean;
  snapshot_ts: string;
  /** Why a first deployment cannot start now, or "" when it can. */
  start_blocker: string;
  /**
   * Why the control plane cannot start a runner for the environment, or "" when it can.
   * Each plan, apply and run of a runbook of the environment fails with this reason.
   */
  no_runner: string;
  /** The installed packs, in the order of their installation. */
  packs: InstalledPack[];
}

export interface CatchUp {
  since: string;
  applied: number;
  failed: number;
  rolled_back: number;
  incidents: number;
  waiting: number;
  narrative: string;
  narrative_source: string;
}

export interface ChainVerification {
  ok: boolean;
  count: number;
  head_hash: string;
  broken_seq?: number;
  reason?: string;
}

export interface Overview {
  now: string;
  as_of: string;
  environments: EnvironmentSummary[];
  state_counts: Record<string, number>;
  waiting: WorkItem[];
  catch_up: CatchUp;
  chain: ChainVerification;
  agent_mode: string;
  planned_clouds: string[];
}

/** A release of S.R.C. that is newer than the control plane. */
export interface NewerRelease {
  latest: string;
  running: string;
  /** The page of the release on GitHub: its notes and its downloads. */
  url: string;
}

/** The version of the control plane. Only an admin gets the newer release. */
export interface VersionInfo {
  version: string;
  newer_release?: NewerRelease;
}

/** Where a token works: "api", the API and git; "mcp", only the MCP server. */
export type TokenScope = "api" | "mcp";

/** A token with which a program works as a person. A list never holds its secret. */
export interface Token {
  id: number;
  name: string;
  /** "personal": made in the dashboard; "device": made by clanker login. */
  kind: "personal" | "device";
  /** Chosen when the token is made; it never changes. */
  scope: TokenScope;
  email: string;
  created_at: string;
  expires: string;
}

/** The answer to a new token: the secret is in it once. */
export interface MadeToken {
  token: Token;
  secret: string;
}

/** The local inference: the model server on the machine of the control plane. */
export interface LocalInference {
  /** False when this control plane cannot start or stop a model server. */
  available: boolean;
  reason?: string;
  url?: string;
  running: boolean;
  version?: string;
  model?: string;
  model_present: boolean;
  model_loaded: boolean;
  started_by_src: boolean;
}

/** The approval settings: policy/approvals.json of the runbooks repository. */
export interface ApprovalSettings {
  repository: string;
  file: string;
  /** The number of different people who approve a change of tier T3: 1 or 2. */
  t3_approvers: number;
  /** True when one person approves alone. */
  one_person_alone: boolean;
  /** The tiers that a person may approve through the MCP server; empty for none. */
  mcp_approve_tiers: string[];
}

/** The language model of the control plane. The API never sends a key. */
export interface ModelSettings {
  mode: string;
  provider: string;
  models: Record<string, string> | null;
  base_url?: string;
  /** The AWS region of the mode bedrock, or the location of the mode vertex. */
  region?: string;
  /** The Google Cloud project of the mode vertex. */
  project?: string;
  key_set: boolean;
  local: LocalInference;
  /** What a start or a stop did. */
  done?: string;
}

export interface TimelineMarker {
  seq: number;
  ts: string;
  env: string;
  layer: string;
  type: string;
  category: string;
  outcome: string;
  work_item: string;
  summary: string;
  tier: string | null;
  kind: string | null;
  actor: string;
}

export interface FutureItem {
  ts: string;
  env: string;
  kind: "scheduled" | "forecast" | "window";
  title: string;
  work_item?: string;
  tier?: string;
  advisory?: string;
  /** Where a forecast comes from when it has no advisory, for example "Volume samples". */
  source?: string;
}

export interface HealthBucket {
  ts: string;
  end: string;
  attainment: number;
  requests: number;
}

export interface TimelineLane {
  env: string;
  cloud: string;
  layers: string[];
}

export interface Timeline {
  now: string;
  from: string;
  to: string;
  lanes: TimelineLane[];
  markers: TimelineMarker[];
  future: FutureItem[];
  health: Record<string, HealthBucket[]>;
}

/** The live state of a component, of an instance or of a node of the topology. */
export type ComponentState = "ok" | "degraded" | "down" | "unknown";

export interface ObservedInstance {
  id: string;
  state: ComponentState;
  version?: string;
  restarts: number;
}

export interface ObservedComponent {
  name: string;
  runtime: string;
  state: ComponentState;
  wanted: number;
  ready: number;
  instances: ObservedInstance[];
}

/** The last report of the observer of one environment. */
export interface Observation {
  schema: number;
  env: string;
  at: string;
  application: string;
  version: { wanted: string; source: string };
  components: ObservedComponent[];
  checks: unknown[];
  volumes: unknown[];
  /** The age of the report, or -1 when no report arrived yet. */
  age_seconds: number;
  /** True when no report arrived for 60 seconds. Every state is then `unknown`. */
  stale: boolean;
}

export interface TopologyNode {
  id: string;
  layer: string;
  kind: string;
  label: string;
  detail: string;
  version: string;
  status: ComponentState;
  badges: string[];
}

export interface TopologyEdge {
  from: string;
  to: string;
}

export interface Topology {
  env: string;
  as_of: string;
  snapshot_ts: string;
  snapshot_reason: string;
  layers: string[];
  nodes: TopologyNode[];
  edges: TopologyEdge[];
  health: HealthSample | null;
}

export interface PostureCell {
  current: string;
  latest: string;
  behind: number;
  status: string;
}

export interface Posture {
  components: string[];
  /** The title of each component that is an installed pack, by the name of the pack. */
  labels: Record<string, string>;
  rows: { env: string; cells: Record<string, PostureCell> }[];
  as_of: string;
}

export interface Identity {
  name: string;
  standing: string;
  elevation: string;
}

export interface Access {
  identities: Identity[];
  active: Grant[];
  history: Grant[];
}

export interface Finding {
  id: number;
  detector: string;
  env: string;
  key: string;
  title: string;
  detail: Record<string, unknown> | null;
  state: string;
  work_item: string;
  at: string;
}

export interface NotificationChannel {
  channel: string;
  configured: boolean;
  targets: string[] | null;
}

export interface NotificationRoute {
  name: string;
  types?: string[];
  tiers?: string[];
  envs?: string[];
  channels: string[];
  audience: string;
  urgency: string;
}

export interface Delivery {
  id: number;
  event_seq: number;
  channel: string;
  target: string;
  status: string;
  attempts: number;
  error: string;
  subject: string;
  at: string;
}

export interface Notifications {
  channels: NotificationChannel[];
  rules: { routes: NotificationRoute[] };
  deliveries: Delivery[];
  rules_source: string;
}

export interface Repo {
  name: string;
  head: string;
  branches: string[];
  clone_url: string;
}

export interface TreeEntry {
  name: string;
  path: string;
  type: string;
}

export interface Blob {
  path: string;
  ref: string;
  content: string;
}

export interface Commit {
  commit: string;
  author: string;
  date: string;
  subject: string;
}

export interface Citation {
  type: string;
  id: string;
  label: string;
}

export interface ChatEntry {
  id: number;
  work_item: string;
  user: string;
  role: "user" | "assistant";
  body: string;
  citations: Citation[] | null;
  at: string;
}

export interface AgentCall {
  id: number;
  role: string;
  work_item: string;
  model: string;
  mode: string;
}

export interface Scene {
  name: string;
  title: string;
  detail: string;
  use_case: string;
  done: boolean;
}

export interface SimState {
  now: string;
  offset_seconds: number;
  scenes: Scene[];
  next: string;
}

export interface JobLog {
  job: Job;
  log: string;
}

export interface PlanJSON {
  plan_sha256: string;
  plan: Record<string, unknown>;
}

export interface RunbookField {
  type: "string" | "integer";
  description: string;
  values?: string[];
}

/** A runbook of the runbooks repository, as `GET /runbooks` lists it. */
export interface Runbook {
  name: string;
  /** The application pack of the runbook: two packs can each have a runbook of one name. */
  pack: string;
  title?: string;
  description: string;
  tier: string;
  incident_mitigation?: boolean;
  inputs?: Record<string, RunbookField>;
  outputs?: Record<string, RunbookField>;
  /** The user who signed the standing approval, or "" when nobody did. */
  standing_approver: string;
  /** When the standing approval was signed, or "" when the core did not record it. */
  standing_signed_at: string;
}

/** The definition of a runbook, without its standing approval. */
export type RunbookDefinition = Omit<Runbook, "standing_approver" | "standing_signed_at">;

/**
 * Whether a person can act on an incident now: resolve it, run a routine runbook, open a
 * debug session or ask the Author to propose a change. `runbooks` are the runbooks of tier T1
 * with a standing approval.
 */
export interface IncidentOffer extends ActionCheck {
  runbooks: RunbookDefinition[] | null;
}

/** The answer of a signature or a revocation of a standing approval. */
export interface StandingApproval {
  pack: string;
  runbook: string;
  signer: string;
  signed_at: string;
}

/** The state of the Slack app of the control plane (`GET /settings/slack`). No token. */
export type SlackState = "not_configured" | "connecting" | "connected" | "disconnected";

/** The newest test message with Confirm, and its click. */
export interface SlackTest {
  channel: string;
  sent_by: string;
  sent_at: string;
  clicked_by?: string;
  clicked_at?: string;
  /** What came, as a person reads it, such as "Click received from alice in acme". */
  text: string;
}

export interface SlackStatus {
  state: SlackState;
  workspace?: string;
  workspace_id?: string;
  app?: string;
  bot_user?: string;
  /** The handle of the bot user, as `/invite @<handle>` names it. */
  bot_name?: string;
  channel?: string;
  channel_name?: string;
  /** When the connection opened with no break since. */
  connected_since?: string;
  reconnects_24h: number;
  last_error?: string;
  /** Slack counts more connections of the app than this control plane holds. */
  warning?: string;
  test?: SlackTest;
  /** False when this control plane does not write its Slack settings. */
  writable: boolean;
}

/** The answer of a check of two tokens: what Slack says of them. The tokens stay on the server. */
export interface SlackDraft {
  draft: string;
  workspace: string;
  workspace_id: string;
  app: string;
  bot_user: string;
  bot_name: string;
  connections: number;
  expires: string;
  warning?: string;
}

/** A channel of the picker. `shared` is a channel of Slack Connect, which is refused. */
export interface SlackChannel {
  id: string;
  name: string;
  private: boolean;
  member: boolean;
  members: number;
  shared: boolean;
  archived: boolean;
}

export interface SlackChannels {
  channels: SlackChannel[];
  /** The workspace has more channels than the list. */
  more: boolean;
}

export interface SlackDisconnect {
  status: SlackStatus;
  /** What became of the bot token. */
  revoked: string;
  /** What to do with the app-level token, which no method revokes. */
  app_token: string;
}

/** The manifest of the Slack app and the link that creates the app with it in Slack. */
export interface SlackManifest {
  manifest: Record<string, unknown>;
  create_url: string;
}
