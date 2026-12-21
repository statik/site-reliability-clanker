# Handoff

State of the work on 2026-11-30. A new session can continue from this file. The history
that no longer matters is in git, in the merged pull requests and in the closed issues.

## Start here

### The goal

S.R.C. is a control plane for an AI site reliability engineer. The owner wants two things
now:

1. **A live end-to-end run on AWS (issue #133).** The core runs as a Nanos unikernel in an
   auto scaling group of one behind an internal load balancer with TLS. Its state is in RDS
   for PostgreSQL. Each job runs in a short-lived Fargate runner with an STS session and its
   OpenTofu state in S3. The core then deploys and operates an application on EKS in an
   existing VPC. The run goes through the product: the wizard (`clanker setup`) or
   `clanker install --cloud aws`. Everything is removed at the end.
2. **Application packs (issue #148).** The core deploys any pack, not only the example
   application Paperboat. Keycloak, Coder, JupyterHub and Posit Connect are packs now. Open
   OnDemand waits for the runtime on hosts.

### State on 2026-11-30

- The local target (kind on Docker, macOS arm64) runs the whole scripted month and the
  four packs in `packs/`.
- The AWS path is built: the home stack, the core image, bootstrap and destroy, the core in
  AWS mode, the Fargate runners, the EKS layers, the installer, the wizard, Amazon Bedrock
  and the setting for the number of T3 approvers. It ran against stand-ins on one
  machine. Since 2026-11-30 it has also run in a real AWS account: the installer and its
  upgrades, the home stack, `00-bootstrap`, and the layers `10-network` to `50-app` with
  Paperboat verified. See "The AWS installer and the live run".
- `scripts/verify/aws-emulator-check.sh` (#208) runs the AWS path against AWS Emulator, a
  local stand-in for the AWS APIs. It applies the home stack, `00-bootstrap`, `10-network`
  and `20-cluster`, and removes everything again.
- The owner set a spend cap of 300 USD for the AWS test, and everything must be removed by
  Friday 2026-12-04 (#133, 2026-11-25). The owner later moved the removal to
  2026-12-25.
- No pull request was open when this file was written.
- The release v0.4.0 (2026-11-20) is older than the AWS installer, the home stack and the
  packs. Build from the main branch. The first release with images comes from the steps of
  `docs/MACOS-RELEASE.md`, "A release with images" (#259).

## What runs now

Everything in this table ran on one Mac, except where a row says otherwise. The control plane
ran on the local target.

| Capability | State |
|---|---|
| First start | `make demo` builds and starts the control plane. `clanker preflight` lists missing tools first |
| Scripted month | `scripts/verify/fresh-run.sh`: the first deployment and ten scenes. A pass is 13 work items at an end state (`WI-0005` `RolledBack`, the others `Done`), a chain that verifies and no error line. Last pass on 2026-11-30 (#201), with no model key, so the agent ran in replay mode |
| Use cases | Blank slate (six layers, each under its own grant), application upgrade with a migration, security patch, failed canary and automatic rollback, PostgreSQL patch, runbooks under standing approvals, drift, incident with a read-only debug session, stale plan, hand-written change through git |
| Restart | `scripts/verify/restart_check.py`: a second control plane waits; a kill during a plan plans again; a kill during an apply fails the work item and revokes its grant |
| Sign-in | OIDC in the core (authorization code with PKCE) and a device flow for programs. `scripts/verify/keycloak-signin-check.sh` signs in against a real Keycloak 26.8.2 over plain HTTP on a private address |
| Changes by git push | An admin or an approver proposes a change with plain git and a token from Settings (#396, `docs/GIT.md`). Since #378 a branch `propose/<name>` of `runbooks` is a policy change: a work item of kind `runbooks-change` that checks the files, takes its tier from the rules at `main` (T3 for rule files, runbooks with a standing approval, a wider `mcp_approve_tiers` and fewer `t3_approvers`, T2 for the rest), merges after the approvals and loads the new policy. This ran in the Go tests of `internal/orchestrator`, `internal/api` (real git against the forge over HTTP) and `internal/policy`, and in `opa test`. `scripts/verify/push_check.sh` passed on 2026-12-03 on its own local environment with the sign-in and real git: refused clone with no token, refused push to `main`, a push of `propose/...` that changed `api_replicas` planned at T2, named the author in the dashboard and the email, was approved by a second person, applied, verified and merged; the author's approval of a T3 change of `10-network` was refused; a fetch with a revoked token was refused. Not run behind the load balancer on AWS |
| Standing approvals | An approver signs and revokes them through the API, also on a core that is not a demo (#183, `scripts/verify/standing_approval_check.py`) |
| T3 approvers | `CLANKER_T3_APPROVERS` (1 or 2) is written into the forge at the first start. Without it, as in `fresh-run.sh`, two people approve T3 (#201) |
| Packs | Paperboat, nginx, Keycloak, JupyterHub and Coder on kind with `scripts/verify/pack_check.py`. See "Application packs" |
| Wizard, local target | `web/scripts/setup-wizard-check.mjs` passed on 2026-11-30 (#201): the first deployment waited as T3 with one approver |
| Google Cloud sign-in and survey | `web/scripts/setup-gcp-signin-check.mjs` passed on 2026-12-03 against the stand-in `scripts/verify/fakegoogle`, never against Google (#388): the sign-in, the project and the read-only survey. See "Google Cloud sign-in" |
| Notifications | Email to Mailpit, and Teams and Discord payloads to the local webhook sink. Slack gets messages only through the Slack app, which ran against a stand-in for Slack only (`scripts/verify/chat_check.py`). See "Approval in Slack" |
| Audit | A hash chain. `fresh-run.sh`, `pack_check.py` and the other checks of a run verify it |
| Dashboard | Served by the control plane at http://127.0.0.1:7070. `pnpm lint`, `tsc --noEmit` and 249 tests pass (#201) |
| Evals | Inspect AI suite in `evals/`. Results in `evals/RESULTS.md`. CI does not run them |
| macOS app | `SRC.dmg` of v0.4.0, signed and notarized. A run of this release is not recorded here. `docs/MACOS-RELEASE.md` has the build |
| Release notices | The macOS app has Sparkle 2.10.1 and Check for Updates… (#260). The wizard shows one line under its header, and the dashboard shows an admin a notice on Overview and Settings, when a newer release is out. Tested with a stand-in for GitHub (`internal/release`, `internal/setup`, `internal/api`), the dashboard tests and `make macos-test`. Sparkle never installed a real update: the key of the updates is not set yet, and no release has an `appcast.xml` (`docs/MACOS-RELEASE.md`, "The key of the updates") |
| iOS app | `ios/build.sh`: 105 tests passed and the app ran in the simulator with the device flow (2026-11-17). Never run on a real phone |
| Site and video | https://statik.github.io/site-reliability-clanker/, built from the main branch. The video uses the owner's ElevenLabs voice |
| Platform code of a new release | A start whose platform code differs from the branch `upstream` of the forge opens the pull request "Update the platform code to release X" and its work item (#258). See "Platform code of a new release" |
| Core on Google Cloud | Runs in the test home since 2026-12-07 (#388, slice 4): the x86-64 image on an `e2-small` of Compute Engine with virtio-net, with its settings from Secret Manager (slice 1b). The Arm image of slice 1a gets no network on C4A or T2A: the gVNIC driver of Nanos 0.1.55 brings up none (nanovms/nanos#2209). Since 2026-12-08 the core calls Gemini on Vertex AI (slice 5). See "The core on Google Cloud" |
| Home stack on Google Cloud | Phase 1 (#388, slice 3) was applied live on 2026-12-04, and phase 2 (slice 4) on 2026-12-07: the core in a managed instance group of one, the dashboard through the IAP tunnel, the admin sign-in through `clanker tunnel`, and autohealing after a stop of the VM. Since slice 6 (2026-12-08) the installer also applies `00-bootstrap` and makes the runner jobs on Cloud Run, and a plan and an apply of a minimal `10-network` ran in them. No removal ran on Google Cloud. See "The home stack on Google Cloud", "Phase 2: the core" and "The runners on Cloud Run" |
| Drift: reconcile, keep or delegate | `scripts/verify/drift_check.py --secret-pack gatehouse` passed on kind with real OpenTofu plans on 2026-12-03 (#394). See "Drift: reconcile, keep or delegate" |
| MCP server | `/mcp` on the core (#427, `docs/MCP.md`): eleven tools that read, six that start work as the routes of the dashboard do, and `decide_work_item`, which approves, rejects or requests changes. Each tool calls one route with the token of the person; each call records `mcp.tool_called`. Since #432 an approval through MCP counts for the tiers of `mcp_approve_tiers` in `policy/approvals.json` (by default T1, T2 and T3; `[]` for none), under the rules of the dashboard, and is refused for work that the same person asked for through MCP (`requested_via` of `workitem.created`), with the page where the person approves. Settings and `GET /settings/approvals` show the list. The tier rules give a change of the file that widens the list to T2 or T3 tier T3, and since #378 a person proposes such a change with git (`docs/GIT.md`, "Change a policy"). #432 was tested with the Go tests of `internal/policy`, `internal/orchestrator`, `internal/agent` and `internal/api` (an MCP client over HTTP), `opa test` and the dashboard tests on 2026-12-04. Before #432, `scripts/verify/mcp_check.py` passed twice on 2026-12-04 on its own local environment with the sign-in (the fake identity provider): the refused approval of the T3 blank slate, its deployment after two approvals in the dashboard, the T1 run of `restart-component` to `Done`, the refused run of a viewer, a revoked token, and the addition of nginx through MCP, refused for approval and rejected. The check now expects the rule of #432 and did not run again. Claude Code 2.1.336 (revision 2026-07-28), Codex 0.160.1 (2025-06-18), opencode 1.16.2 and pi 1.3.0 (2025-11-25) each connected with a token, listed the tools and called a tool; Claude Code ran against a local stand-in for the model. Claude Desktop is not supported: its connectors reach only a public address. Not run behind the load balancer on AWS |
| Token scopes | Each token has the scope `api` (the API and git) or `mcp` (only `/mcp`), chosen when it is made and never changed (#433, `docs/MCP.md`). The gate checks the scope of each request before its route, on every path but `/mcp`, and records `token.refused`; the tokens of a database from before the scope get `api`. On 2026-12-04 a token made by the core of the main branch kept working after the new core started on the same database, with the scope `api`; with the new core on a local PostgreSQL and the fake identity provider, a token of scope `mcp` listed the tools and called one through MCP, and got 403 with its scope on `GET /api/v1/me`, the decision route, the stream of events, `git ls-remote` and `git push --dry-run`; the revoked tokens got 401 on both. The form in Settings made a token of scope `mcp` by default, and the list showed where each token works. `scripts/verify/mcp_check.py` with the new check of the scope did not run yet. Not run behind the load balancer on AWS |

`scripts/verify/README.md` describes each check and its result line.

## Platform code of a new release

Decided by the owner on 2026-12-02 (#258). `docs/PLAN.md` section 12, row Forge, has the
design.

- The first start seeds `main` and the branch `upstream` with the release tree. An install
  from before #258 gets `upstream` at the first commit of `main` at its next start that can
  plan.
- Each start that can plan compares the release tree with `upstream`. When they differ, the
  core commits the release on `upstream` and opens the pull request from
  `platform-update/<release>-<commit>`, the merge of `main` with the release. The changes on
  `main` stay. A file that both sides changed keeps the version of `main`; the title, the
  description and the trigger of the work item name it.
- The mode and the content of a file merge apart, as in git (#395). The addition of a pack
  writes the files of the pack without the executable bit, and that is no conflict when a
  release changes the content of such a file. The file keeps the mode of `main`.
- The merge counts a file of `main` as unchanged when its content is the copy that a release
  on `upstream` gave the same path (#395). No person edited such a file, but it can differ
  from the common commit: an earlier update kept the copy of `main` of a file that
  conflicted, or the record of the release tree after an addition kept the files of `main`
  while the update of that release was open. The update gives the file the copy of the new
  release, with no conflict. So a start after an addition opens a new update when the
  update of the release that runs is still open. A file that a person or a work item sets
  back to the exact copy of an older release also gets the copy of the newer release, and
  the pull request shows that change. A forge that kept an old copy of a pack file in an
  earlier update gets the new copy in the next update whose release tree differs from
  `upstream`. This ran in the Go tests only.
- The work item has the kind `platform-update`. It plans only the layers that the pull
  request changes and that have state: outputs, or an apply that ran, also one that failed.
  On a cloud it leaves out `00-bootstrap`, which the installer applies. With no such layer,
  or when the plans change nothing, the core merges the pull request without an approval.
  A conflict is also a finding of the detector `platform-update`, on the approval page.
- When the work item of a newer release waits for approval, or ends `Done` because its plans
  change nothing, each older update of the same environment that did not start its apply
  becomes `Superseded` (#379): its pull request is closed, its plans are superseded, and
  the audit log has `workitem.superseded`. The reason names the newer work item. An update
  in `Applying` or `Verifying`, or one that runs again as another work item, is left alone.
  A decision on the older one answers 409 with the name of the newer one, its request in
  chat says "Superseded by WI-…", and the catch-up does not count it. The check runs in the
  plan of the newer work item, under the lock of the environment, so no apply of the older
  one can start at the same time. This ran in the Go tests and the dashboard tests only.
- A change to a module now touches each layer whose stack uses the module, for every pull
  request. A hand-written change to `modules/aws/bucket` touches `00-bootstrap` and is
  refused on AWS.
- Ran on 2026-12-02 with `clanker up` on this machine, with its own data directory and
  database, without kind. A first start and a restart opened nothing. Release 2 changed
  `00-bootstrap` (a row of outputs stood in for its state) and `50-app` (no state): the
  work item planned only `00-bootstrap` with real OpenTofu, waited for two approvals as T3,
  applied, and merged the pull request, and `main` had the change of `50-app`. Release 3
  changed only a comment: the plan changed nothing, and the pull request merged. A restart
  after it opened nothing. Not run on AWS or with a real deployment on kind.

What the live environment sees after the next upgrade of the core: one pull request
"Update the platform code to release X" with every platform change since the release of its
first start. Its work item plans `20-cluster` (the failed apply counts as state) and
`10-network` when the release changed it. Layers 30 to 50 are not planned. While the work
item is open, the failed blank slate cannot run again; after the update is `Done`, "Run
again" of the blank slate plans from the new `main` and applies 30 to 50.

Limits:

- A core manages one environment, so the work item plans only that one. The plan has no
  order of promotion across environments.
- A blank slate that waits for approval keeps the commit that it planned.
- A rejected pull request is not opened again for its release. The next release brings its
  changes again, because `main` does not have them.
- A newer release while an update pull request is open opens a second one that has the
  changes of both. When its work item waits for approval, or ends `Done`, the older update
  becomes `Superseded` (see above). A newer release that merges without a plan supersedes
  nothing: reject the older one.
- The update is not rolled back automatically.
- A hand-written pull request whose plans change nothing still ends `Done` with its pull
  request open, as before #258.
- Since #378 the `runbooks` repository has the same update: "Update the runbooks and the
  policies to release X", a work item of kind `runbooks-update` that a person approves.
  See "The update of the runbooks" below.
- A core that stands by does nothing; the next start that can plan does it.
- A failure is in the log, in the event `platform.update_failed` and in a finding of the
  detector `platform-update`. Only the core can push `upstream` and the release branches.

## The update of the runbooks

Built for #378 (`runbooks/README.md`, "The update of this repository"; `docs/PACKS.md`
C.8). The `runbooks` repository has its own `upstream` and its own pull request "Update the
runbooks and the policies to release X", from the release tree of `runbooks/` with the
approvals file of the setting and `jobs/<pack>/` of each installed pack. Its work item has
the kind `runbooks-update` and the path of a policy change (`docs/GIT.md`, "Change a
policy"): the check of the files, the tier of the rules at `main`, at least T2, the
approval, the merge and the load of the policy. It never merges without an approval. An
addition or a removal records the release tree of the runbooks on `upstream` too. A forge
from before #378 gets `upstream` at the head of `main` at the start, after the move of the
runbooks of the first pack.

Ran on 2026-12-04 on this machine, without kind, each core with the sign-in of the fake
identity provider and its own data directory, database and ports, in replay mode:

- The core of the commit before #371 started with Paperboat and nginx. Its runbooks
  repository had the four runbooks of Paperboat in `jobs/` and none of nginx, and alice
  signed the standing approval of `restart-component`.
- This core on the same data moved them to `jobs/paperboat/` and opened two pull requests:
  the update of the platform code, which merged without a plan (no layer had state), and
  the update of the runbooks. The second added `jobs/nginx/restart-component.json` and
  `.sh`, `policy/repository.rego` and its test, changed `README.md`, `tier.rego` and
  `tier_test.rego`, and set the executable bit of the four scripts of Paperboat, which the
  move of #371 had dropped. Its work item was T3 by `unclassified-runbooks-change`, because
  the rules of that forge have no section for it. Before the approval the Runbooks list had
  no runbook of nginx. After alice and bob approved, it was Done, the list had
  `nginx/restart-component` and the four runbooks of Paperboat, and the signature of alice
  stayed. A restart opened no pull request. The audit chain verified, and the log had no
  error line.

What the live installation sees at its next upgrade: the same two pull requests. The
update of the runbooks adds `jobs/<pack>/` for each pack after the first, brings the changed
runbooks of new pack versions and the policy files of the release, and sets the executable
bit of the moved scripts. It is T3, so it needs the approvers of tier T3 (one with
`t3_approvers` 1). Until it merges, the restart and the mitigations of a pack after the
first are refused as before. Not run on AWS.

## The AWS installer and the live run

### What is built

- **Home stack** (`internal/setup/stack/aws`, its own `README.md`). An internal Application
  Load Balancer with TLS: an ACM certificate with DNS validation in a public Route 53 zone of
  the same account, with one name for the core and one for Keycloak. The core image in an
  auto scaling group of one (`t4g.small`, IMDSv2) with the health check of the load balancer
  on `/livez`, the liveness of the core (#308). RDS for PostgreSQL 18 on `db.t4g.micro`. A customer KMS key and SecureString
  parameters below `/src/<env>`. Keycloak 26.8.2 on Fargate, which imports
  `internal/setup/stack/keycloak-realm.json`. The root `/` of the Keycloak name redirects to
  the dashboard, not to the welcome page of Keycloak, which asks for an admin of the master
  realm and refuses every request through the load balancer (#228). ECR, an ECS cluster and the Fargate task
  definition of the runner (ARM64, no task role). The role of the core is the broker
  principal. Two phases: phase 2 adds the core and the runner task definition.
- **Core image.** A Nanos disk image, arm64 with UEFI boot, with the kernel of the release
  (`release.Nanos`, 0.1.55: it boots on Graviton, and 0.1.56 faults in early boot). A
  release brings it as the asset `clanker-core-arm64.img.gz`, and the installer streams it
  into an EBS snapshot with the EBS direct APIs and registers the image with the AWS SDK,
  with no `ops` on the machine of the person (#269). A build from a checkout, or another kernel with
  `--nanos`, makes the image with `ops image create -t aws`, which the person must install.
  The image holds no setting of an installation: the core starts with `--instance-settings`
  and reads its environment, its region and `CLANKER_PARAMETER_PATH` from the user data that
  the launch template of the home stack writes (#269; until then the image held
  `CLANKER_PARAMETER_PATH` and `AWS_REGION`, #155). Its arguments include
  `--exit-delay=2m`: a core whose start fails prints the error and waits 2 minutes before it
  stops, because a stopped instance has an empty console (#231).
- **Core in AWS mode.** It reads its settings from Parameter Store with the role of its
  instance. With `CLANKER_AWS_BOOTSTRAP` (the outputs of `00-bootstrap`: the roles and the
  state bucket) and `CLANKER_AWS_RUNNER` it plans and applies the first deployment (layers
  10 to 50).
  Without one of them it stands by and logs the missing setting (#169). Account inputs reach
  the layers through `CLANKER_AWS_LAYER_VARIABLES`. The scrubber of the core and the log of
  the installer hide such a value by one rule: a value of 8 bytes or more everywhere, a
  shorter one only where it stands as a whole token, not inside a word (#292).
- **Writer lock (#293).** A core holds the session advisory lock 7070002 of its database
  while it runs (`internal/store/writer.go`). The session of the lock sets
  `tcp_keepalives_idle` 20 s, `tcp_keepalives_interval` 10 s, `tcp_keepalives_count` 3 and
  `tcp_user_timeout` 60 s for itself, and the client side of that connection has the same
  keepalives, so PostgreSQL ends the session of a core that stopped without closing it after
  about a minute. The core logs the values that PostgreSQL reports and warns when one is not
  applied. A waiting core tries the lock every 2 seconds instead of a blocked
  `pg_advisory_lock`, so a waiter that stops leaves no request that could get the lock. It
  listens from its start: `/healthz` answers 503 "the control plane starts", and while it
  waits "waiting for the writer lock; held by a session since <start>, last active
  <time>"; the log names the process, the start, the last activity and the client address
  of the holder at once and then every minute. A start that fails after it took the lock
  ends the session before the wait of `--exit-delay`. On SIGTERM or SIGINT the core stops
  its HTTP server and ends the session before it exits.
- **Database restart or failover (#296).** The session of the writer lock is the one session
  of the pool of the core: every statement runs on it, and the pool never opens another one
  (`store.ErrWriterLost`). So a core that lost its session cannot write, also not while
  another core holds the lock. A request whose client left ends its statement with a cancel
  request, not the session. The core pings the session every 2 seconds. When it ended, the
  program keeps running: each request gets 503 "the database connection was lost;
  reconnecting", the work of the control plane stops (its context ends), the core takes the
  lock again as at its start (it waits while another core holds it; tries again after 1 s,
  2 s, 4 s and then every 5 s), builds the control plane again, ends the interrupted work as
  `Reconcile` does at a start (a running job is lost, an apply in progress fails), and
  records `core.database_reconnected` with `lost_at` and `outage_seconds`; the Audit page of
  the dashboard lists it (the Activity page lists work items only). The dashboard shows
  "Reconnecting" and opens a new event stream 5 seconds after the browser gives up on one
  that answered 503. A write that must not fail, such as an append to the audit log, still
  stops the process while the database answers; when the database does not answer, it ends
  only the goroutine of the work (`store.Unwritable`). The pool of the core has the keepalives of the lock on both ends, so
  a core that dies in a transaction leaves no row lock for longer than about a minute.
  `store.Open` (no lock, no keepalives) is now used only by the tests. A transaction must not
  begin on the context of a request: a failed rollback on an ended context makes pgx close
  the session, and so the lock.
- **Liveness (#308).** `/livez` answers 200 while the core makes progress, also while it
  starts, waits for the writer lock or connects again to its database, and 503 "the core made
  no progress for <time>" after `stuckAfter` (2 minutes) without a step of the supervisor of
  `up` (a change of the gate: a try to connect, a report of the holder of the lock, the start
  or the end of a control plane) and, while a control plane serves, without a check of the
  watch of its writer lock (`store.Writer.Checked`, every 2 seconds). The longest normal gap
  is about a minute: the report of the holder while the core waits for the lock, and a
  statement or a connection on a dead network, which the keepalives and timeouts end. The
  target group of the core checks `/livez` (every 15 s, unhealthy after 3), and the group
  keeps the health check type `ELB`: a database outage or a wait for the lock no longer
  replaces the core, a core that hangs is replaced about 3 minutes after its last progress,
  and a core that exits as before. The load balancer also sends requests to a core that is
  not ready; it answers them with 503 and the reason. `/healthz` stays the readiness for
  people, the dashboard, the wizard and the last step of the installer.
- **Identity provider at the start (#162).** A core whose identity provider does not answer
  its discovery document, such as Keycloak that restarts or starts at the same time after an
  outage, no longer stops. It tries again for up to 10 minutes (pauses of 2 s that double up
  to 30 s, 20 s for each try), logs each failed try with the issuer and the error, and
  `/healthz` answers 503 "waiting for the identity provider <issuer>; try <n> failed". Each
  try is progress for `/livez`. After 10 minutes the start fails with the error of the last
  try, so a wrong issuer still stops it. A setting of the sign-in that is not valid fails at
  once.
- **Runners.** `build/runner/Dockerfile` (#143). A runner is one Fargate task (#141). The
  state is in S3 (#149). A remote runner has a start grace of 5 minutes, and every runner
  route is bound to the runner key of the first fetch (#139, #185). The core gives the job
  only to a first fetch from the private address of the task that it started: it reads the
  address of the network interface of the task with `ecs:DescribeTasks` at that fetch. A
  fetch from another address gets 403 and binds nothing, so a job token that someone read in
  `RunTask` or `DescribeTasks` opens nothing (#182). The runner must reach the core directly:
  through a load balancer or a proxy every first fetch is refused. A stopped job interrupts
  its programs and waits for them (#181).
- **EKS token.** No layer needs the AWS command line, and the runner image has none (#285).
  The `kubernetes` and `helm` providers of layers 30 to 50, the wait for the load balancer
  address in `40-platform` and the kubeconfigs of the broker run
  `clanker eks token --cluster NAME --region NAME`. It presigns STS `GetCallerIdentity` with
  the AWS SDK and the credentials of its environment, as `aws eks get-token` does, and prints
  an `ExecCredential` that expires after 14 minutes, so the client renews it during a long
  apply. The runner sets `TF_VAR_eks_token_command` to its own program for each job on AWS:
  `/usr/local/bin/clanker` in the runner image, and the clanker of the installer (in the
  macOS app `Contents/MacOS/clanker`) when it destroys the layers. Go tests, kubectl 1.37
  and the kubernetes provider 3.5.0 against a stand-in API server, and
  `aws-core-check.sh` with the new runner image checked the token; no live EKS cluster has
  taken one yet.
- **EKS layers.** `10-network` uses the existing VPC and changes nothing in it. Each layer
  with an AWS provider (10 to 40) puts the required tags of the organization
  (`required_tags`) on what it creates: in the `default_tags` of its provider, in the launch
  template of the nodes and in the tags annotation of the NLB (#284).
  `20-cluster` has Graviton nodes (`t4g.medium`) and an access entry for the operator. The
  launch template names the
  cluster security group, because a participant of a shared VPC cannot use its default
  security group (#248). `40-platform` puts Envoy Gateway
  behind an internal NLB in the private subnets (#150, #161, #176). The broker gives debug
  and runbook jobs a kubeconfig that uses `clanker eks token` (#176, #285). The debugger is
  bound to the Kubernetes role `view` (#180).
- **Private API server (#398).** `20-cluster` turns the public endpoint of the EKS API
  server off and keeps the private one, with no public access ranges
  (`platform/stacks/aws/README.md`, "The API server"). The cluster security group admits
  port 443 from the address ranges of the VPC (the rule that existed), from the security
  groups of the core, the runners and the router, and from the access ranges of the
  installation outside the VPC. The home stack gives the last two to the layer as
  `cluster_api_security_group_ids` and `cluster_api_cidrs` in `CLANKER_AWS_LAYER_VARIABLES`.
  With the public endpoint off, public DNS gives the name of the endpoint its private
  addresses, so a machine with a route into the VPC resolves it without DNS forwarding; in
  the VPC the private hosted zone of EKS needs `enableDnsSupport`, `enableDnsHostnames` and
  `AmazonProvidedDNS`, which a shared VPC's owner controls and the nodes need anyway.
  `clanker uninstall` (step 1) and `clanker destroy --cloud aws` resolve the name and dial
  port 443 before they change anything, and stop with the reason when no address answers;
  `clanker install` reports the same test without stopping. The change of a cluster that
  exists is an in-place update (`tests/endpoint_update.tftest.hcl` of `20-cluster`, with the
  real provider), and the new rules come seconds after it. Not seen live yet: the update,
  its duration ("a few minutes" in the API reference), the list of public ranges that EKS
  reports afterwards, and the private hosted zone of EKS in a shared VPC.
- **EBS volumes are gp3 (#398).** Every volume that S.R.C. makes names gp3 in its code: the
  root volume of the core (the image that the installer registers, and the launch template
  of the core for `/dev/sda1`, which also covers an image that `ops` made with gp2), the
  20 GiB root disk of each node (the launch template of the node group), the volumes of a
  host (`modules/aws/host`) and RDS. `internal/setup/volumetype_test.go` fails when an AWS
  layer or module, the home stack or the Go code makes a volume, a launch template mapping
  or an image mapping without gp3, or a launch template or node group that leaves the type
  to a default. `30-data` deletes the StorageClass `gp2` that EKS makes in a new cluster
  (in-tree provisioner `kubernetes.io/aws-ebs`) with `clanker eks remove-gp2`, unless a
  volume or a claim names it. The cluster has no EBS CSI driver, so that class could
  provision nothing, and every pack uses `efs-rwx`; a gp3 class would need the driver and a
  role that no pack uses. Not seen live yet: the first live run of the step, and whether
  EKS makes the class again after its deletion (no AWS source says).
  The mapping of the core image can still say gp2. The code has two causes, and no AWS
  call was made to find out which one produced the image that was seen live. (1) An image
  that `ops` makes, which is the path of a build from a checkout or of `--nanos`, gets gp2
  from `ops`, and the installer does not change it; the running disk is gp3 only because
  the launch template names gp3. (2) A run reused the recorded image of the same release,
  kernel and core binary and did not register again, so an image that an installer before
  #403 registered with gp2 stayed. The second cause is fixed: a run of a release that
  registers its own image (`releaseKernel`) now replaces a recorded image whose root volume
  is not gp3 (`replaceNotGP3`). The first cause is open: the `ops` image needs a second
  registration from its snapshot, and the AWS stand-in of the install tests would need
  `RegisterImage` for it. `RegisterImage` itself keeps the `VolumeType` of the mapping.
- **Bootstrap and destroy.** `clanker bootstrap --cloud aws` and `clanker destroy --cloud aws`
  move the state of `00-bootstrap` into its bucket and out again (#164).
- **Installer.** `clanker install --cloud aws --env NAME --profile NAME` runs ten steps:
  preflight, inputs (network, router, zone, required tags found by a dry run), phase 1,
  Keycloak through the load balancer, the runner image, the application images, the core
  image, `00-bootstrap`, phase 2, health. On an upgrade, phase 2 waits for the instance
  refresh that replaces the core, and fails with its reason when it fails. Health passes
  when a healthy target of the load balancer is an instance of the launch template version
  of the group, and `/healthz` answers 200 from this machine (#255; tested with the
  stand-ins, not yet on AWS). Since the load balancer checks `/livez` (#308), a healthy
  target can be a core that is not ready yet: the step waits up to 2 minutes for `/healthz`
  and fails with its reason ("the core runs, but it is not ready: … answers HTTP 503: …"),
  apart from a core that this machine cannot reach. The core names its release in the header `X-Clanker-Version` of
  `/healthz`, and the check fails when it names another release than the run (#261).
  `clanker uninstall --cloud aws` runs seven steps and reports success only when nothing with
  the tag of the environment is left (#173, #203). A run after a failure goes on from the
  failed step. Inputs and state are in `~/.clanker/aws/<env>/`. The apply of `00-bootstrap`
  and the destroy of each layer go through a saved plan and the guard of the layers, as
  the home stack does: a plan that imports, or that changes or deletes a resource without
  `clanker_env=<env>` and not part of one with it, is refused before anything is applied
  (#210). Tested with stand-ins of OpenTofu, not yet on AWS.
- **Tag policy of the organization (#221).** The step Names and tags and step 2 of the
  installer read the effective tag policy of the account (`organizations
  DescribeEffectivePolicy` with `TAG_POLICY`, through the SDK; a member account may call
  it). For each required tag that a rule names, the step shows the allowed values or
  patterns, offers the plain values in a list, and names the resource types that enforce the
  rule. Before anything is created, both refuse a key in another case than the rule and a
  value that no allowed value or pattern matches (one `*` stands for any text; the case
  counts), when the rule has `enforced_for`: AWS refuses such a tag on those types, as it
  did with `aws_kms_key` and `aws_lb_target_group` in the first live run. The refusal names
  the key, what the rule allows and the types, never the value. A value that home.tfvars
  keeps is checked too. A rule without `enforced_for` is only logged. An account in
  no organization or with no tag policy has no rules. When the policy cannot be read, such as
  without `organizations:DescribeEffectivePolicy`, the step says why and the dry run of a
  launch checks the tags alone, as before. Tested with the stand-ins, not yet on AWS.
- **Release images (#259).** The owner builds each release on the release Mac with `make`
  (`docs/MACOS-RELEASE.md`, "A release with images"): `make release-images` pushes the
  runner image and the application images (linux/arm64) to `ghcr.io`, `make dmg ...
  RELEASE_IMAGES=dist/images.json` builds the binaries, of which all but
  `clanker-linux-arm64` (the binary of the core) carry a manifest with the digests and the
  SHA-256 of that binary (`internal/release`), and `make publish` uploads the release with
  `gh`. A release build copies the images by digest into ECR (go-containerregistry, reading
  `ghcr.io` without a sign-in) and makes the image of the core from the disk image of the
  release (#269): no Docker, no `ops`, no checkout. `make release` builds that disk image
  with `ops` on the release Mac (`scripts/release/coreimage`), and the manifest pins its
  SHA-256, its sizes and its kernel. A development build, `--source DIR`, or the option
  "Build from a checkout of S.R.C. (development)" of the wizard build the images from a
  checkout as before. No release with images exists yet.
- **OpenTofu in the release (#268).** A release runs one pinned release of OpenTofu,
  1.13.11 (`internal/tofu/opentofu.sums`, from the GPG-signed checksum file of the release;
  CI and the runner image use the same version, and a test checks that). The macOS app
  carries it as `Contents/MacOS/tofu` for both processor types, signed with the app. A
  released terminal binary downloads the zip once into `~/.clanker/tools/tofu/<version>`
  and checks its SHA-256 against the pin in the binary. A development build runs the `tofu`
  on `PATH`. Step 1 of the installer and of the removal chooses the program and logs it;
  the home stack and `00-bootstrap` run only that program, with the plugin cache
  `~/.clanker/plugin-cache`. "Check this machine" of a release build no longer asks for
  OpenTofu. The local target still runs the `tofu` on `PATH`.
- **Wizard.** The AWS path of `clanker setup` has the steps Where to run, Check this
  machine, Sign in, Network, Language model, Names and tags, Review, Create and Done, with
  Remove after Done or after a failure (#177, #198). The macOS app shows the same wizard.
  When the record of the environment shows a finished installation, the review compares it
  with the run, from this machine alone: the images that the run builds, the replacement of
  the instance of the core, the inputs that differ from home.tfvars, and the parts that stay.
  The button and the step after the review say Apply changes, and `/api/state` has
  `upgrade: true` (#254).
  Each run applies `00-bootstrap` and records in `install.json` the SHA-256 of its code: the
  files of the stack and of the modules that it uses, from the files that the layers come
  from. The review says "Change: Layer 00-bootstrap, from the code of vX" when the code
  differs, and Keep when it is the same. Phase 2 records a SHA-256 of each setting that the
  inputs of the installer decide: the model settings, `CLANKER_T3_APPROVERS` and
  `CLANKER_AWS_LAYER_VARIABLES`. The record never holds a value. The review names the
  settings that change, for example "Change: Parameters (1 setting changes:
  CLANKER_AWS_LAYER_VARIABLES)". A record of an earlier version gives Change with "not
  recorded". The compare does not cover the settings that come from resources of the stack
  or are random (the database URL, the signing key, the client secret, the runner task),
  nor the role in `operator_principal_arn`, which the review cannot know without AWS (#291).
  The app and a released `clanker` deploy their own release (#261). The wizard shows the
  release of the app and the release of the core that runs (from `install.json`), and the
  review of a run that changes it starts with "Upgrade from vY to vX". Of two builds after
  the same tag, the one with more commits after it is newer: `v0.4.0-93-g15b4430` is newer
  than `v0.4.0-76-gb108597`. Two builds have no known order when one has changes that are
  not committed, or when both have the same number of commits and another commit (#291).
  A run of an older release than the core that runs stops at step 1 unless the person
  confirms the downgrade: `--allow-downgrade`, or the box on the review. The schema of the
  database only adds tables and columns, so an older core can open it; no test ran one.
  Done shows the
  dashboard and the two users of Keycloak, admin and approver. The page fills a password field
  for each from `POST /api/aws/password`, with Show and Copy. Copy writes the value with
  `navigator.clipboard.writeText` in the click. On 2026-12-02 a test harness with a
  WKWebView in the default configuration clicked Copy on Done at `http://127.0.0.1` with
  real mouse events, and the pasteboard held each password. The app itself did not run
  this check (#265).
- **The network of an environment that exists (#227).** When the state of the home stack
  (`home.tfstate`) holds resources, `/api/state` has `used_place`: the region, the network,
  the subnets and the access ranges of home.tfvars. So a wizard that starts again, or a
  sign-in that cleared the choices, still knows them. The step Network surveys that region,
  chooses that network, marks it "used by this environment" and says that the run keeps it.
  Another network or a new one would replace the core, the database and the load balancer:
  the step disables its button, says to remove the environment first and offers Remove…
  (Back from there returns to the step), and `POST /api/aws/place` refuses it with the
  command `clanker uninstall`. The choice of that network keeps the subnets of
  home.tfvars. After Remove the state holds no resource, and any network can be chosen. On
  the review, a state without the check of the account (`preflight`) while the plan is not
  blocked makes the page run the review once more, so the button follows the result without
  Back and Continue; while the check is missing, the page says that Create waits for it and
  offers Check the account. A task of the wizard that runs disables Create with a line that
  says so. The page of the live run that had a review and no check was not reproduced: the
  server sets both together, so this is a recovery, not a fix of a known cause. Tested with
  the stand-ins and the browser walk, not yet on AWS.
- **Page of the control plane (#270).** For an environment that is installed on AWS, the
  wizard and the app open on Done, the page of the control plane, with no AWS sign-in.
  `/api/state` then describes the control plane on AWS: `dashboard_url` is the address
  from the result of the installer, `dashboard_up` says whether its `/healthz` answers from
  this machine (2 s timeout; the answer is kept 3 s, and `?fresh=1` checks again),
  `dashboard_version` is the release in `X-Clanker-Version`, and `dashboard_error` says
  why it does not answer. Before the installation ends the address is empty. For the local
  target the fields describe the control plane on this machine, as before. The page has
  Open the dashboard: a new tab in a terminal; in the app, the default browser, because the
  app sends every address that is not on this machine there, so the redirects to Keycloak
  work and the wizard stays in its window. When the dashboard does not answer, the page says
  why and what to check, with Check again. Change or upgrade… and Remove… ask for the AWS
  sign-in when the wizard has none, then go on to a new review or to the removal; Back on
  the sign-in returns to the page. Tested with the stand-ins only; the app did not run it.
- **Passwords of Keycloak.** `clanker password --env NAME --user admin|approver` prints one
  password and nothing else (`| pbcopy` on macOS). The wizard and the command read the
  output `<user>_password` from `home.tfstate` on this machine, so they need no AWS
  sign-in and no OpenTofu. The password goes into no state of the wizard, job line, log
  or error. The last line of `clanker install` gives the command (#265).
- **AWS sign-in.** The wizard and `clanker install` sign in with IAM Identity Center through
  the device code flow of the AWS SDK, with a profile, or with the AWS keys of the
  environment. The token and the role credentials stay in memory; the cache of the AWS
  command line gets the token only when the person asks. Each program gets the keys in its
  environment. Before each step the installer renews the keys or checks the profile; a
  sign-in that ends makes the step wait for a new one and then go on (#220). The check of
  the sign-in calls STS through the SDK, and the profiles come from `~/.aws/config` and
  `~/.aws/credentials`, so the step Sign in needs no AWS command line. The survey of the
  wizard (the regions, the networks, the Tailscale routers in ECS, the IAM policy
  simulator), the test of the path to a network, the zones, the dry run of a launch, the
  check of the Bedrock models, the preflight of the review, step 2 of the installer, the
  token and the images of the registry, the watch of the core in phase 2, the wait for an
  instance refresh, the check of the health, the removal with its proof that nothing is
  left, and the state bucket and the setting of `clanker bootstrap` and `clanker destroy`
  call AWS through the SDK too, with the same API operations, so the rights do not change.
  An SDK call whose credentials ended gives the same new sign-in as the check of the
  sign-in: the review answers 409, and a step of the installer waits for the sign-in. A
  check of a bucket follows the region that S3 names for a bucket of another region, as the
  AWS command line did. The look-up, the tag and the removal of the machine image of the
  core, and the sign-in of a profile of IAM Identity Center (the device code flow, which
  saves the token for that profile), use the SDK too. While a step waits for a new sign-in
  of such a profile, Sign in in the notice of the step signs it in, and Continue goes on.
  So the wizard and the installer need no AWS command line, and "Check this machine" does
  not ask for it (#220). The Go tests answer the SDK with `internal/setup/awstest`, a
  stand-in of the account in the wire formats of the SDK; `TestMain` of `internal/setup`
  and `cmd/clanker` sends any other SDK call to a closed port. The stand-ins of
  `web/scripts/fixtures/aws-account` have no `aws` program: the fixture account of
  `awstest` reads the images and the snapshots that the `ops` stand-in records, and records
  their tags and their removal.
- **Amazon Bedrock.** The core calls the Converse API with the role of its instance (#195).
  The home stack gives that role `bedrock:InvokeModel` on the chosen inference profiles, and
  the installer and the wizard check each model with one call before anything is created
  (#198).
- **T3 approvers.** `--t3-approvers` and the choice on the first page of the wizard become
  the parameter `CLANKER_T3_APPROVERS`. The default is 1 (#201).
- **The database of the core (#298).** Its own parameter group (family `postgres18`): TCP
  keepalives 30/10/3, so PostgreSQL ends the session of a core that stopped within about a
  minute; `idle_in_transaction_session_timeout` of 1 minute; `log_lock_waits`. The URL of
  the core sets `statement_timeout` to 5 minutes on each of its connections. The storage
  grows from 20 GiB up to 100 GiB. Four CloudWatch alarms (free storage, CPU credits,
  connections, free memory) have no action, because the stack has no notification channel;
  the core can read them later with `cloudwatch:DescribeAlarms`. The class is
  `db.t4g.micro` for a test environment and `db.t4g.small` for production: "Environment
  for" on Names and tags, `--database-class`, the input `database_instance_class`. A
  database without a choice keeps `db.t4g.micro`. The step "Apply the parameters of the
  database" before phase 2 restarts the database once when RDS shows the new group as
  `pending-reboot`, and the record keeps the SHA-256 of `database.tf`, so the review says
  Change when the settings of the database change. The plan guard refuses a plan other than
  the removal that replaces or deletes the database. `tests/upgrade.tftest.hcl` plans an
  upgrade of a database that runs with the real AWS provider, which reaches no API, and fails
  on a replacement.
- **A standby database in a second zone (#299).** `database_multi_az`: a check box under
  "Environment for" on Names and tags with what it adds each week (about twice the price
  of the database), on by default for production and off for a test environment, and
  `--multi-az true|false`. An environment that exists keeps its choice. The review says
  Change when it changes, and that RDS changes it online. Open point from #296: the target
  group marks the core unhealthy after about 45 seconds of 503, so a failover of one to two
  minutes can still make the group replace the core.
- **The data of the database (#297).** Automatic backups for 7 days by default, with
  point-in-time restore (`database_backup_days`, 7 to 35: Names and tags, `--backup-days`),
  and deletion protection. A run that changes the release takes the manual snapshot
  `clanker-<env>-core-upgrade-<from>-to-<to>-<time>` before phase 2, waits for it, keeps the
  newest 3 of upgrades, and logs how to restore; `install.json` keeps its name until the run
  ends. The removal takes `clanker-<env>-core-final-<time>` after it stops the core (default
  yes: the box on Remove, `--final-snapshot=false`), turns off the deletion protection as its
  own step before the destroy, deletes the snapshots of upgrades, and keeps the name of the
  final one in `install.json`; the proof of the removal leaves it out.
  `clanker restore-drill --cloud aws --env <env> [--snapshot <id>]` restores a snapshot into
  a new database next to the one that runs, checks its audit chain over a read-only session
  from this machine, and deletes it again. The Go tests ran it against the stand-in of RDS
  with a real PostgreSQL; it has not run against AWS. The README of the home stack says how
  to switch the control plane to a restored database by hand.
- **Old images (#399).** The last step of a run, after the check of the dashboard, keeps the
  machine image of the core that runs and the one that passed the check before it, and
  deregisters the other images of the environment with their snapshots: images that the
  account owns, named `clanker-<env>-*` and tagged `clanker_env = <env>`. A failure warns
  and the run passes. `install.json` keeps the two images (`checked_core_images`); a record
  of an earlier version takes the image of its finished installation as the one before, so
  the first upgrade with this step already removes the older images. The runner repository
  keeps the tag of the release that runs, the tagged images of the last
  `runner_releases_kept` releases (default 5) and untagged images for a day; the
  application repository keeps every tagged image and untagged images for a day. The Go
  tests ran the step against the stand-in of EC2, with images of a look-alike environment,
  without the tag, of another owner and with another name, and `tofu test` checks the
  lifecycle policies. Neither has run against AWS.
- **Secrets.** The permission boundary of the agent roles denies the parameters of the core,
  parameter reads by path and `ecs:DescribeTasks` (#146, #153). The key of the parameters is
  used only through Parameter Store, by the role that applies the home stack, the core role
  and the execution role of Keycloak (#163).

### What ran

- Ran, against stand-ins on one machine (no call to AWS):
  - `scripts/verify/aws-core-check.sh` on 2026-11-30 (#201): the core in AWS mode against
    `fakeaws` and MinIO read its settings, explained and reviewed the first deployment
    through a stand-in for Bedrock, and planned and applied the fixture layers 10 to 50 in
    runner tasks after one approval.
  - `scripts/verify/aws-bootstrap-destroy-check.sh`, `runner-image-check.sh`,
    `core-check.sh`, `keycloak-signin-check.sh`.
  - `scripts/verify/nanos-check.sh`: Nanos 0.1.56 under TCG and 0.1.55 under HVF on a
    laptop (#155).
  - `tofu test` of the home stack: 19 runs (#201).
  - `web/scripts/setup-aws-survey-check.mjs`: the AWS wizard in a real browser against the
    stand-ins of `web/scripts/fixtures/aws-account` and the fixture account of
    `scripts/verify/fakeaccount` for the SDK (#220), with Create, Create again after a
    failure, Done and Remove (#177, #198, #201), a sign-in with a stand-in of IAM
    Identity Center that ends during Create again and goes on after a new sign-in (#220),
    and the review of a second run of the same checkout under Apply changes (#254), and
    the passwords on Done with Copy (#265). The walk starts the fixture account and the
    wizard itself, and starts the wizard again twice after Create: the page of the control
    plane with no sign-in, a dashboard that does not answer and then answers after Check
    again, and the sign-in of Change or upgrade… and of Remove…, which go on to the review
    and to the removal (#270).
  - The installation of a release build, in the Go tests of `internal/setup` only (#259):
    the images copied between two registries in memory (an image and an index, a manifest
    with another digest refused, the digest checked after the copy), the binary of the core
    from a test server with its SHA-256 checked (a changed binary refused and removed), the
    stand-ins of `web/scripts/fixtures/aws-account` for tofu and ops, the fixture account
    of `internal/setup/awstest` for the SDK, and no call of Docker or make. `make release`
    with a test images file wrote the manifest into the darwin and linux-amd64 binaries and not into `clanker-linux-arm64`, and the darwin
    binary showed only aws, tofu and ops under "Check this machine". `make publish` ran with
    a stand-in for `gh`. `make release-images` never ran: it pushes to the real registry.
  - The pinned OpenTofu (#268), on 2026-12-02: the CI checks of every stack (`fmt`,
    `init`, `validate`, `test`) with OpenTofu 1.13.11; a second `tofu init` of the home stack
    took each provider from the plugin cache; an unsigned `scripts/macos/package.sh` put the
    universal `tofu` into the app (225 MB in the app, about 46 MB more in the image), and
    `codesign --verify --deep --strict`, `tofu version`, and `init` and `validate` of the
    home stack with that signed program passed. The `tools` stage of the runner image built
    for linux/arm64 with the new checksum. The download of a release build, its checksum,
    and an install and removal with the downloaded program ran in Go tests against a test
    server only. The Developer ID signature, the notarization and the Intel half of `tofu`
    did not run.
  - `scripts/verify/aws-emulator-check.sh` on 2026-11-30 (#208), 0 failed checks. See the
    next section.
  - The image of the core from the disk image of a release (#269), in the Go tests of
    `internal/setup` against a stand-in of EBS and EC2 on HTTP that checks the SHA-256 of
    each block and of the snapshot: the blocks, `CompleteSnapshot`, `RegisterImage` with the
    tags, a download with another SHA-256 (no image, the snapshot deleted), a failed block,
    and a run after a stopped upload. `make release` with a test file of images ran
    `scripts/release/coreimage` with `ops` 0.1.47 and Nanos 0.1.55, and `publish.sh` uploaded
    the asset to a stand-in for `gh`. QEMU booted a disk of a test build of the core with
    the UEFI firmware of EDK2 (`virt`, GICv3, no acceleration): the core read its user data
    from a
    stand-in of IMDSv2 and stopped at Parameter Store. No snapshot and no image were made in
    AWS.
- Ran against the real account, read calls only: the survey of the step Network
  (2026-11-17), the list of Bedrock inference profiles and one Converse call to each default
  model (#195, #198), and a data-only `tofu plan` for the routing of the profiles (#198).
- Created in the account, once: on 2026-11-18 a Nanos probe with the nightly kernel booted on
  one `t4g.small` in a private subnet. The instance, the image, the snapshot and the security
  group were removed. The real core never ran there.
- The kernel on EC2 (Graviton, `t4g.small`): 0.1.55 boots; 0.1.56 faults in early boot.
  On 2026-11-30 the core image with 0.1.56 showed UEFI and then "Synchronous Exception" on
  the console, and the image with 0.1.55 booted. Core images with 0.1.55 then booted on the
  first installation and on two upgrades (2026-12-01 and 2026-12-02), and each time the core
  answered `/healthz` behind the load balancer.
- A live upgrade (#293): after the installer reported the instance refresh as done, the
  dashboard stayed down. Each new core logged "another control plane writes to this
  database; waiting until it stops", and the group replaced it about six minutes later for
  a failed health check of the load balancer; the next one waited the same way. A core that
  stopped without closing its session had left the writer lock in RDS, which uses the
  default parameter group and so the keepalives of the operating system (about two hours).
  A reboot of the database ended that session. The issue names the first upgrade after
  #269 as the likely trigger: its phase 1 changes the user data, which replaces the core
  with the old image, and phase 2 replaces it again. The code shows one way to leave a dead
  session: a core whose start failed after it took the lock, for example on settings of the
  new release, kept the lock during `--exit-delay` and then exited without closing the
  session. The fix of #293 is not yet run on AWS. It ran on this machine only:
  - Two cores of the branch (`clanker up --cloud aws`, no AWS call) on one PostgreSQL 18.7:
    the first answered 503 "the control plane starts" and then 200; the second answered
    503 with the holder and logged it; about 1 second after a SIGTERM to the first, the
    second answered 200, and no session of the lock was left. A stop ends the requests that
    run, such as an event stream of the dashboard, so it does not wait 5 seconds for them.
  - PostgreSQL 18.7 (tests and CI) and a throwaway 17.12: the four settings have the
    context `user`, and a session over TCP reads them back as set.
  - `internal/store`: a holder in a Docker container takes the lock with the settings of the
    writer, on a Docker network that it shares only with the server, and the test takes it
    off the network without closing its session. A new writer got the lock 62 seconds later.
    Without the settings it still waited after 2 minutes. A waiting writer reports the
    holder with its process, start, last activity and client address.
  - `cmd/clanker`: `/healthz` answers 503 with the holder while a core waits and 503 "the
    control plane starts" after it took the lock, and the handler of the control plane
    after the start; a start that fails on unreadable `CLANKER_AWS_LAYER_VARIABLES` after it
    took the lock lets the next core in at once.
  - `internal/setup` with the stand-ins: phase 1 of an upgrade passes the version that the
    group runs, phase 2 does not, and a stack that changes the launch template gets one
    instance refresh, not two; a core that is not healthy is not kept. `tofu test` of the
    home stack with mock providers: the variable reaches the group while the template
    changes. A plan of OpenTofu with `terraform_data` showed that `coalesce` gives the kept
    version while the latest version is unknown, so the group shows no change. No plan with
    the AWS provider ran.
  - Nanos 0.1.55, from its source only: on an ACPI power button event (the fixed event, a
    `PNP0C0C` device or the `ACPI0013` generic event device, which the arm64 build also
    probes) the kernel sends SIGTERM to the program and powers off 30 seconds later
    (`UNIX_SHUTDOWN_TIMEOUT_SECS`). Which event EC2 raises on a Graviton instance at a stop,
    and whether the core gets the SIGTERM there, is not checked.
- The core across a database outage (#296) ran only on this machine, in tests and with two
  real cores, with PostgreSQL 18.7; not on AWS, not with RDS and not with a failover:
  - `internal/store`: after `pg_terminate_backend` of the session of the lock, the writer
    finds the end within 2 seconds, a new writer gets the lock, and a write of the old
    writer fails with `ErrWriterLost` while the new one holds it. When the pool may open a
    second session, that write worked (the test fails). A `docker restart` of a PostgreSQL
    container: the writer finds the end, its write fails, and a new writer gets the lock
    when the server is back and reads the data from before. A statement whose context ends
    after 200 ms keeps the session and the lock; with the default of pgx it ended the
    session (the test fails). `Unwritable` panics while the database answers and ends only
    its goroutine when the session ended; `audit.Log.MustAppend` does the same. Only this
    test covers the loops that call it (monitor, detector, notifier): the test of the core
    below runs a core that stands by, so no monitor, detector or plan ran in it.
  - `web`: the provider of the event stream opens a new stream 5 seconds after the browser
    closed one (fails without the reopen) and leaves a reconnect of the browser alone.
  - `internal/store`: a writer whose session ends while it waits for the lock returns
    `ErrWaitEnded`; `up` then connects again instead of stopping.
  - Two cores of the branch (`clanker up --cloud aws --fake-aws`, stand-by, fake sign-in) on
    one PostgreSQL 18.7 container on this machine. A `docker restart` (under a second): the
    holder found it at its next ping and held the lock again 40 ms later. A `docker stop`
    of 30 s: `/healthz`, a write and a read answered 503 "the database connection was lost;
    reconnecting"; 2 s after `docker start` the core answered 200 and wrote. With the second
    core waiting, a stop of 15 s: both answered 503 during it, the first took the lock again
    and the second waited ("waiting for the writer lock; held by …"), one session held the
    lock, and both programs kept running; after a SIGTERM to the first, the second answered
    200 about 1.5 s later. In a browser the Audit page listed `core.database_reconnected`,
    the header showed "Reconnecting" during an outage and "Live" after it, and the list got
    the new event without a reload.
  - `cmd/clanker`: `up` on AWS in stand-by, with a fake sign-in. The test ends the session
    of the core and keeps new sessions out of the database: `/healthz`, a write and a read
    answer 503 "the database connection was lost; reconnecting". Another session takes the
    lock meanwhile: when new sessions may come in, the core answers 503 "waiting for the
    writer lock; held by …" and refuses a write. When that session gives the lock back, the
    same process holds it again, answers 200, writes, and the audit log has one
    `core.database_reconnected` with the outage.
- The gateway on EKS (#304): `40-platform` made one Envoy pod behind the internal NLB, with
  `externalTrafficPolicy: Local` and no cross-zone load balancing. The two nodes are in two
  zones. The node without the pod never passed the health check of the NLB, and 6 of 10
  requests got an answer. The fix runs two Envoy pods spread over the zones, with a
  `PodDisruptionBudget`, and turns on cross-zone load balancing of the NLB (see
  `platform/stacks/aws/README.md`). It ran on throwaway kind clusters only, not on AWS: on
  two workers in two zones, the upgrade from one pod and three restarts each ended with one
  pod in each zone; on one node with no zone label both pods ran. It reaches the live
  environment as a platform update.
- A live blank slate on 2026-12-02 (#305) applied every layer, and then its verification
  failed after 90 s: "check ready got no answer, version unknown". The new NLB of
  `40-platform` was still in its first health checks (`Elb.InitialHealthChecking`). The
  application answered from the machine of the operator about 4 minutes after the apply.
  The work item ended `Failed`, and Run again refused it. The fix for #305 is not yet run on
  AWS. It ran in the Go tests and the dashboard tests only:
  - The verifier of a first deployment (kind `blank-slate`) first waits up to 10 minutes for
    the address of the application to answer at all, with any status, and then starts the
    90 s window. With no answer it fails with "the address of the application gave no
    answer for 10 minutes; a new load balancer can take several minutes". Other work does
    not wait, so a broken change still rolls back after 90 s. The wait is an HTTP request
    through the network of the core, not a read of the target health, so the role of the
    core needs no new permission.
  - Verify again (`POST /work-items/{id}/verify-again`, approver or admin) runs the
    verification of a work item that failed in it again, without a plan or an apply:
    `Failed`, then `Verifying`, then `Done`, or `Failed` with the new reason. It never starts
    a rollback. The dashboard shows it where it showed only "find the cause with a debug
    session", with Open a debug session next to it.
- The same day the detector opened an incident while the new load balancer had no healthy
  target, the Investigator escalated it, and the incident ended `Failed` with no action
  (#314). An escalated incident now waits in `NeedsHuman`, is listed under Needs you and
  counted with the approvals, and offers an approver or an admin Resolve with a note, Run a
  routine runbook, Open a debug session and Propose a change (the Author). Only Resolve ends
  it. At start the core moves an incident that is `Failed` with an `incident.escalated`
  event to `NeedsHuman`. This ran in the Go tests and the dashboard tests only, not on AWS.
  Since #320 an incident never ends `Failed`: a debug session, a diagnosis or a mitigation
  that fails or does not help also hands it to a person, with what was tried and why it did
  not help, and the start moves every `Failed` incident to `NeedsHuman`.
- The Runbooks page has Run for each runbook (#320): under a standing approval the run
  starts at once; without one it waits for the decision of an approver, and an approval runs
  the requested commit with the requested inputs. A failed run offers Run again on its page.
  `POST /runbooks/{pack}/{name}` answers with the work item of the run, no longer 409 without a
  standing approval. This ran in the Go tests and the dashboard tests only.
  Since #326 the person who asked for such a run does not count among its approvers unless
  `{"t3_approvers": 1}` lets one person approve alone, the broker checks the approvers of
  the grant of a decided run, and an incident records each run again of its runbook runs.
- The failed blank slate of #305 stayed `Failed` after a later update of `40-platform` ended
  `Done` (#314). A failed work item now becomes `Superseded` when a later work item of its
  environment ends `Done` after it applied at least one of its layers and every layer that
  the failed one did not apply, and passed its verification. The catch-up does not count it
  as a failure, and its page links the later work item. At start the core marks the failures
  of earlier runs the same way. This ran in the Go tests and the dashboard tests only.
- Liveness (#308) ran in tests on this machine, and on AWS through one restart of the
  database (next item). `cmd/clanker` with a clock of the test: `/livez` stays 200 through 5
  minutes of tries to connect every 5 seconds and 5 reports of a holder of the lock 1 minute
  apart, answers 503 "the core made no progress for 2m0s" 2 minutes after the last step, and
  follows the checks of the watch while a control plane serves (fails without the steps or
  without the watch). The outage test of the core above: `/livez` 200 before the outage,
  during it and during the wait for the lock. `tofu test` of the home stack: the target
  group of the core checks `/livez` (fails with `/healthz`). `internal/setup`: the health
  step passes once `/healthz` answers 200 behind a healthy target, and fails with the reason
  of a core that stays not ready.
- Ran in a real account since 2026-11-30: the installer and its upgrades, the home stack,
  `00-bootstrap`, and the layers `10-network` to `50-app` with Paperboat verified. Also a
  work item of a platform update, an incident with a read-only debug session, and a snapshot
  of the database before an upgrade. On 2026-12-03 the database restarted, and the core rode
  it out: `/healthz` answered 503 "the database connection was lost; reconnecting", `/livez`
  answered 200, and the core was not replaced.
- Proven in that account:
  - IAM: the applier and planner roles with their scope policies, the permissions boundary
    and the tags of the organization. The plans and applies of the layers 10 to 50 ran
    under them, after the fixes #238, #271, #284, #301 and #332.
  - The runner jobs on Fargate: each plan and apply ran as a Fargate task with STS grants
    for its job. So the trust policies and the session tags allow a tagged grant, and the
    network between a task and the core works: each task fetched its job from the core.
  - The tag rule of the organization for launches by Auto Scaling and EKS: the EKS node
    group of `20-cluster` launched after #284 put the tags of the organization on launches,
    and so did the auto scaling group of the core.
  - PostgreSQL 18.3 on `db.t4g.micro` for the database of the core, with the parameter group
    of #303, the restart above, and a restore drill whose audit chain of 272 events verified.
  - PostgreSQL 17.10 for the database of the application, in `30-data`.
- Not tested in AWS itself, and why:
  - That the key policy refuses the planner: only the emulator checked it. The simulator of
    the live audit does not evaluate resource policies.
  - That a trust policy refuses a session without the session tags: the simulator of the
    live audit does not evaluate trust policies.
  - The start times of Fargate tasks: the runs did not record them.

### The AWS Emulator check

`scripts/verify/aws-emulator-check.sh` (#208) runs AWS Emulator 1.0.918 in Docker with
telemetry off. No call goes to AWS. It runs the home stack in two phases,
`clanker bootstrap --cloud aws`, the core as a process in AWS mode with the session of the
role of the core, the blank-slate work item with the real stacks of `platform/stacks/aws`,
and `clanker uninstall --cloud aws` twice. `scripts/verify/README.md` lists the settings,
what each AWS service does in the emulator, and the workarounds.

- Ran on 2026-11-30 (#208), 0 failed checks: the home stack applied in two phases, the
  bootstrap moved the state of `00-bootstrap` into the bucket, the core read its settings and
  got STS sessions with the role of its instance, the work item applied `10-network` and
  `20-cluster` in runner tasks and stopped at the known gap of `30-data`, and two removals
  removed everything. The emulator evaluates IAM and KMS policies, so the run also shows that
  the planner cannot read the settings of the core.
- The runs found two defects of the removal: #202 (fixed in #203) and #204 (fixed in #205).
- Gaps of the emulator: ECS tasks are not real containers (`fakeaws` serves ECS and
  Bedrock), EKS has no pods, the RDS endpoint does not speak PostgreSQL, IAM is not
  evaluated for ECS, and S3 Control cannot be reached. Layers `40-platform` and `50-app` and
  Paperboat do not run there.

### The AWS permission audit

`platform/stacks/aws/permissions.yaml` (#272) lists the AWS calls that the planner and the
appliers make for the layers 10 to 50, so that one pass finds each missing permission before
an apply. Each entry names the actions, the resource ARN that IAM tests, the context keys
that decide the call, and its source. It has:

- the calls of the provider to create, read, update, delete and tag each resource;
- the calls that a service makes with the rights of the role: the service-linked roles,
  `iam:PassRole`, KMS for the default keys, the admin secret of RDS in Secrets Manager, the
  tag action of each tagged create, and `ec2:RunInstances` and `ec2:CreateTags` for the
  launch template of the node group;
- the reads of a plan, and the state in S3.

Two tools read it:

- **The CI check** (job `platform`, `aws`): `scripts/verify/aws-permissions-check.sh`. OpenTofu
  renders the policies of `00-bootstrap` with the real AWS provider and fake keys
  (`tests/permissions.tftest.hcl`); no call goes to AWS. Then `permaudit check` evaluates
  each entry against the inline policy, the two scope policies and the boundary of its role:
  Allow, Deny, `NotResource`, wildcards and the condition operators of the policies. An entry
  with `gap` must stay refused, so that the fix of the gap must remove the mark. An entry
  fails when its decision depends on a context key that it neither gives nor lists as
  absent. The script gives two made-up tags with `-required-tag`; they join each create and
  tag call, so a policy that refuses a tag key other than `clanker_*` fails the check. The
  check does not see: resource policies (an entry with `expect: resource-policy` trusts the
  key policy of an AWS managed key), service control policies, and calls that the table does
  not list. It takes the resource type of each action from the Service Authorization
  Reference; where AWS authorizes otherwise, the check is wrong in the same way as the
  table. `eks:CreateCluster` has no resource type there, but EKS tests the cluster ARN (a
  live apply under the scope statement `ClusterOfThisEnvironmentOnly`, and the policy of the
  EKS user guide to create a cluster). Its entry has `simulate`: the simulator gets `*`
  without the scope policy, and the check proves that this form decides as the call. A Go
  test also fails when a layer, or a module that it calls, uses an AWS resource or data
  source type that the table lacks.
- **The live audit** (read only, never in CI). Run it with the credentials of the account:

  ```
  go run ./scripts/verify/permaudit simulate -env <env> -account <account-id> \
    -region <region> -out "${TMPDIR}/permaudit-<env>.txt" \
    -required-tag <key>=<value> -context aws:RequestedRegion=<region>
  ```

  Add `-zone-id <zone> -app-domain <domain>` (the inputs `dns_zone_id` and `app_domain` of
  `00-bootstrap`) to check the calls of the record of the packs; without them the audit
  leaves those calls out.
  Give one `-required-tag` for each tag of `required_tags`, so that a service control policy
  that requires the tags on a create sees them on each create and tag call. Give each
  global key that the
  first report lists as missing with `-context KEY=VALUE`. The tool takes the
  credentials from the standard chain of the AWS SDK (`AWS_PROFILE` or the keys of the
  shell) and refuses them when `sts:GetCallerIdentity` names another account. It calls
  `iam:SimulatePrincipalPolicy` for `planner` and each `applier-<layer>`
  (`arn:aws:iam::<account>:role/clanker/clanker-<env>-<role>`); the caller needs that action
  on those roles, and nothing else. It refuses an `-out` path inside a git checkout, because
  the report has account details. The report lists each refusal with its decision, the
  matched statements (policy and position), whether the boundary and the organization allow
  the call, and the context values that the simulator missed. A batch that IAM refuses is an
  ERROR row, and the audit goes on. The header says what the simulator does not evaluate:
  resource policies (IAM cannot simulate them for a role), resource control policies and
  rights in Kubernetes.

First result (2026-12-02), offline: each entry is allowed. The only refusals were
`iam:GetRole` on the service-linked roles of EKS, the EKS node group, Auto Scaling, RDS and
EFS (#271); only the one of the node group was seen live, and #274 allows all five.

First live run (2026-12-02, with the tags only on the launch of the nodes): a service
control policy refused `ec2:CreateVpc` and `rds:CreateDBInstance` without the required
tags, and allowed them with the tags. The simulator refused `eks:CreateCluster` on the
cluster ARN with no matched statement. #284 puts the required tags on every layer, gives
them to each create and tag call of the audit, and adds `simulate` to the entry of
`eks:CreateCluster`. The live audit has not run again since #284, and the exclusion of a
policy (`PolicyExclusionList`) of that entry has not run live.

### The rehearsal of a plan

Before an approval on AWS, the core rehearses each plan that changes something (#273). It
reads `platform/stacks/aws/permissions.yaml` from the forge at the commit of the plan and
takes the entries of `applier` of the layer: the state calls, and for each changed resource
type the entries of the phases of its action (create: create and read; update: update and
read; destroy: delete; replace: all three). Each create and tag call gets the required tags
of `required_tags` in `CLANKER_AWS_LAYER_VARIABLES`, and each call gets
`aws:RequestedRegion` with the region of the environment. An entry with `simulate` gets its
simulated form, so `eks:CreateCluster` and the EKS calls on ARNs that it does not take (#300, #398) go to
the simulator as `*` without the scope policy and give no false refusal. The core then calls
`iam:SimulatePrincipalPolicy` for the role `applier-<layer>` of the output `identities` of
`00-bootstrap`, in batches (one role, resource, context and left-out policies each). A call
that IAM throttles waits 1 s, then twice as long each time, six calls at most; the whole
rehearsal stops after 3 minutes, because the plan holds the lock of the environment.

The simulator cannot say whether the left-out policies refuse a call on its own resource. So
for each call whose simulation leaves policies out, the core reads those policies from IAM
(`iam:GetPolicy`, `iam:GetPolicyVersion`), each once, and evaluates the call on its own
resource with the evaluator of the offline check (`internal/iampolicy`). A Deny there is a
refusal: "This apply would be refused: eks:UpdateClusterConfig on
arn:aws:eks:<region>:<account>:cluster/clanker-<env>/* by the statement
ClusterOfThisEnvironmentOnly of the policy clanker-<env>-scope. The IAM simulator does not
take this resource, so the core evaluated the policy on it". Before this check, the rehearsal
of the 20-cluster update of #398 allowed `eks:UpdateClusterConfig` on the cluster ARN, and the
apply was refused.

What it shows:

- The plan keeps the result (`rehearsal` of the plan in the API). The approval page shows
  each refusal under "What changes" and over the decision buttons, as "This apply would be
  refused: <action> on <resource> by <what refuses it>": the denying statement (line and
  column of its policy), a service control policy of the organization, the permission
  boundary, or no statement that allows it. A refusal whose result lacked a context key
  says so. Approving stays possible.
- The request for approval (`approval.requested`) has the texts in
  `permission_warnings`; each notification shows them as facts `Warning`.
- The log of the plan job and the event `plan.rehearsed` have the numbers and the texts.
- A rehearsal that could not run, or not in full (no table at the commit, a table that is
  not valid, a role that `00-bootstrap` does not name, a call that IAM refused or still
  throttled), says so on the same page and in the same warnings. It never fails a plan.
- Resource types of the plan with no entry of the applier are listed as not rehearsed.
- The calls of `clanker host run` have no resource type, so the plan gives them by address
  (#369). A change of `module.app_<pack>.terraform_data.host_step[...]` or
  `module.app_<pack>.terraform_data.licence` in 50-app selects the applier entries with
  `resource: clanker host run` for the phases of its action. The table writes the pack as
  `{pack}` in their `arn` (the deploy document and the kit document), and the rehearsal puts
  the pack of the module address there, once for each pack. The offline checks use the pack
  `connect-vm`. The plan of the addition of a pack has no instance ID, so the entry of
  `instance/*` is all that the simulator can test for the host. The other commands of the
  core (`clanker host snapshot` and the others) are not rehearsed yet.
- The simulator takes the form of a call that the table gives, and AWS can test it on
  another ARN. EKS does so for some calls (path ARNs, #300), and the scope policy refuses an
  EKS call on any ARN that its `NotResource` list lacks: a live platform update passed the
  rehearsal and then failed at `eks:UpdateClusterConfig`. So an entry of the table has
  `form: guessed` when its ARN is only the form of the reference, or a suggested one, and no
  live call showed it. The rehearsal then lists its actions in `guessed` and the page, the
  log and `permission_warnings` say that these calls were not rehearsed in full, also when
  the simulator allows them. A Go test (`TestEachEntryOfACallThatTheScopeRefuses...`) reads
  the `Deny` statements with `not_resources` in `platform/modules/aws/agent-identities` and
  fails for each entry with an `eks:` action that they refuse, if the entry has neither the
  source `seen live #N` nor `form: guessed`. Only EKS is on the list of the test
  (`formUnreliable`); add a service when a live call shows the same for it. The test cannot
  know the real ARN of a call: it makes each unverified form visible.
- The local target, and a plan that changes nothing, have no rehearsal.
- A layer that is planned at apply time (on a first deployment 20 to 50, where #248 and
  #300 failed) has no plan before the approval, but it has a preview of its resources
  (`layer_previews`). The core rehearses the resources of the preview as creates, with
  the same table and the same simulator, at the commit of the work item (#355). It keeps the
  result in the preview (`rehearsal`). The approval page, `approval.requested`
  (`permission_warnings`: "Layer 20-cluster (planned at apply time): …") and the event
  `plan.rehearsed` (`preview: true`) show it as for a plan. The preview does not know the
  actions of the plan: the rehearsal assumes creates, which is what the plan of such a layer
  must be. A resource with `count` or `for_each` is rehearsed as one that exists. A preview
  with an error has no rehearsal. The layer is rehearsed again when it is planned, after the
  approval; that rehearsal does not stop the apply.

The role of the core gets `iam:SimulatePrincipalPolicy` on the five applier roles of its own
environment in the home stack (statement `RehearseTheAppliesOfThisEnvironment`); the next
run of the installer applies it. Until then each rehearsal ends with AccessDenied, which the
page shows as "not rehearsed in full". It also gets `iam:GetPolicy` and `iam:GetPolicyVersion`
on the three scope policies of its environment (statement `ReadTheScopeOfThisEnvironment`).
Until the installer applies that statement, the rehearsal says that it did not check the
calls whose resource the simulator does not take.

The reads of the left-out policies ran only against a fake IAM in the tests, never against
AWS.

### The path ARNs of EKS

For some calls EKS checks another resource than the one that the Service Authorization
Reference names. The refusal is a 403 "User is not authorized to perform this action", with no
message and no resource in CloudTrail, and the IAM simulator allows the call.

What was seen live:

| Calls | ARNs that EKS checks | Status |
|---|---|---|
| `CreateAddon` and the tags of the new add-on | `:/createaddon` | Refused without the path (#300), created with it (#301). Which of the two calls needed it was not seen |
| `UpdateClusterConfig` on a cluster that exists | `cluster/<name>` and `cluster/<name>/<something>` | Probed (#398), below |
| `UpdateClusterVersion`, `DeleteCluster`, the tags of the cluster | The same two, by the same shape | Not probed |
| `CreateCluster`, `CreateNodegroup`, `CreateAccessEntry`, `AssociateAccessPolicy` | The ARN of the reference | They worked under the scope |

The first guess for #398 was that EKS checks the REST path of the call, such as
`:/clusters/<name>/update-config`. It was wrong: the probe below shows that EKS checks no
path ARN for `UpdateClusterConfig`. The scope statement `ClusterOfThisEnvironmentOnly` passed
`cluster/clanker-<env>` and refused the second resource, which matches
`cluster/clanker-<env>/*`. The statement now passes `cluster/clanker-<env>/*` as well. A
cluster name cannot contain `/`, and the `/` after the name is required, so `clanker-<env>2`
and `clanker-<env>-core` do not match. The scope still passes `:/createaddon` and
`:/clusters/<name>/addons/*`, which #300 and #301 saw live. The calls on node groups, add-ons
and other kinds already have their `<kind>/<name>/*` ARNs in the scope. Whether EKS checks
them in a nested form too (for example `UpdateNodegroupConfig` on the cluster ARN and the
node group ARN) is not known; the scope passes the cluster ARN, `cluster/<name>/*` and
`nodegroup/<name>/*`, which covers that shape.

The scope refuses no `eks:Describe*` or `eks:List*` call, so their form does not matter to it.

How the second resource was found, without a change to a cluster. A temporary role, with the
tags that the organization requires, had the policies of `applier-20-cluster`. Each call was
`update-cluster-config` on the existing cluster with its present settings. That call answers
`InvalidParameterException` when it is authorized, and `AccessDeniedException` when it is
not. Three steps:

1. Remove layers. With the boundary, the inline policy and the three scope policies, the call
   was refused. Without the boundary, still refused. Without `scope-tags`, still refused.
   Without `clanker-<env>-scope`, authorized. Then each statement of that policy alone:
   only `ClusterOfThisEnvironmentOnly` refused.
2. Deny one ARN. The role assumed a session with a session policy that allowed `eks:*` and
   denied `eks:UpdateClusterConfig` on one resource. A Deny on `cluster/<name>` refused the
   call. A Deny on each path form (`:/clusters/<name>`, `:/clusters/<name>/update-config`,
   `:/updateclusterconfig`, `:/*`, `update/*`, and the node group, add-on and access entry
   ARNs) did not.
3. Deny everything but one ARN. A Deny with `NotResource` of `cluster/<name>` alone refused
   the call, so EKS checks a second resource. Adding `cluster/*` or any EKS ARN to the
   `NotResource` stopped the refusal, and adding path ARNs did not, so the second resource is
   an EKS cluster ARN. Adding `cluster/<name>/*`, `cluster/<name>*` or `cluster/clanker-*`
   stopped the refusal; `cluster/*-test` and `cluster/[a-b]*` did not. So the second
   resource matches `cluster/<name>/*`.

The same probe works for the other calls: change the action and the candidate ARNs. The
rehearsal now evaluates the scope policy on `cluster/<name>/*` (`permissions.yaml`, the entry
of `UpdateClusterConfig`), and refuses an update when the scope would deny it. The change to
`scope.tf` takes effect only when `00-bootstrap` is applied through the installer.

### What CloudTrail shows after an apply

After each apply job on AWS, the core records a check in `trail_checks` that is due 15
minutes after the end of the job (`orchestrator.TrailDelay`): CloudTrail delivers most events
within 5 minutes, and some later. The detector reads the due checks each minute. For each,
it calls `cloudtrail:LookupEvents` with the user name of the STS session of the grant
(`WI-…-G-…`), from one minute before the job to one minute after it, page by page (50 events
a page; the API answers two calls a second, so a throttled page waits 1 s, then twice as long
each time). It looks in the region of the environment and in `us-east-1`, where CloudTrail
records the calls of IAM. The event history has the management events of 90 days, not the
data events, so the reads and writes of the state in S3 are not in it. That IAM events are
in `us-east-1` only, and that the calls of a service with the rights of the session have
the user name of the session, is what the CloudTrail documentation leads to expect; neither
was seen live.

Each event gives an IAM action: the event source without `.amazonaws.com` (`monitoring` is
`cloudwatch`) and the event name. Some events of S3 have another name than their action, for
example `PutBucketEncryption` for `s3:PutEncryptionConfiguration` and `HeadBucket` for
`s3:ListBucket`; `permtable.ActionOf` maps those. A call that a service made with the rights of the session
(a forward access session) is under the same user name, with `userIdentity.invokedBy`. An
action that no `applier` entry of the layer lists, in the table at the commit of the apply
or on `main`, becomes a finding of the detector `permission-trail` for a person, with the
first event, its `invoked_by` and its error code. `sts:GetCallerIdentity` needs no permission
and is left out. A table action that ends in `*` covers the actions that it matches. The
finding of an action of a layer opens once (`permission-table-gap:<env>:<layer>:<action>`).
It names the apply in its title and detail, and has no work item: the work item that handles
it is the change that adds the action to the table. So it stays on the list of open findings.

A lookup that fails, or that finds no call yet, runs again 15 minutes later, three times at
most; then the check ends as `failed` with the event `trail.check_failed`. A check that ran
writes `trail.checked` with the number of calls and the unlisted actions.

The role of the core gets `cloudtrail:LookupEvents` in the home stack (statement
`ReadTheCallsOfTheApplies`). The action has no resource type, so it cannot be limited to the
sessions of the appliers: it reads the management events of the whole account. The next run
of the installer applies it; until then each check fails with AccessDenied.

This ran only against a fake CloudTrail in the tests, never against AWS.

### The calls of the roles of the cluster

The roles that `20-cluster` makes below `/clanker-workload/<env>/` (`clanker-<env>-cluster`,
`-node` and `-efs-csi`) carry AWS managed policies that act on every resource of the account
(#212, #356). AWS and the controllers in the cluster use them: EKS and its service controller
the cluster role, the node, the VPC CNI and the agent of EKS Pod Identity the node role, and
the controller of the EFS CSI driver its own role through Pod Identity. A `Deny` that misses
one of their calls stops the cluster, so their scope grows only with calls that were seen.

- `platform/stacks/aws/workload-permissions.yaml` lists the calls of these roles: role,
  caller, actions, resource ARN, context and source, as in `permissions.yaml`. The core does
  not read it, so an older core never meets its fields.
- `00-bootstrap` makes `clanker-<env>-scope-workload` (`scope_workload.tf` of
  `modules/aws/agent-identities`), and `20-cluster` attaches it to the three roles. It has one
  statement: no EKS and no EKS Auth call outside `cluster/clanker-<env>` and
  `cluster/clanker-<env>/*`. `applier-20-cluster` may attach it (`iam:PolicyARN`), and the
  boundary keeps every agent role from changing it (`NoBoundaryEdit`).
- `scripts/verify/aws-permissions-check.sh` checks offline that no `Deny` of the boundary or
  of the scope refuses an entry of the table, and that the boundary allows it. The AWS
  managed policies are not in the repository, so the check does not see their Allow.
- Two Go tests in `internal/permtable` guard the scope. One fails for a `Deny` of
  `clanker-<env>-scope-workload` whose actions no entry of the table lists. The other fails
  for an entry of an action that a `Deny` with `not_resources` refuses, when the entry has
  neither the source `seen live #N` nor `form: guessed`.
- `permaudit workload-calls` reads the calls of the three roles from the event history of
  CloudTrail. It looks up the events that name each role (`ResourceName`) and keeps the
  `AssumeRole` calls of EC2, EKS and EKS Pod Identity. Then it reads the calls of each of their
  sessions by its name, in the region of the environment and in the region of the global
  services. It keeps only the calls whose session issuer is the role. It paces
  `LookupEvents` to fewer than two calls a second in each region, and reads the tags of the
  network interfaces and security groups that the calls name and that still exist. It writes
  `<role>-assume.jsonl`, `<role>-calls.jsonl` and `summary.json` to a directory outside any
  git checkout with mode 0700, and prints the summary with the account ID masked:

  ```
  go run ./scripts/verify/permaudit workload-calls -env <env> -region <region> \
    -out <directory outside the checkout>
  ```

  The caller needs `cloudtrail:LookupEvents`, `ec2:DescribeNetworkInterfaces` and
  `ec2:DescribeSecurityGroups`; the tool changes nothing. The calls of the 90 days of the event
  history come into the table with the source `seen live #356` and the tags that their
  requests and resources carry. Only then can the scope get its tag statements: network
  interfaces by `cluster.k8s.amazonaws.com/name` and the tag of the primary interface of each
  node, security groups by `kubernetes.io/cluster/clanker-<env>` or `aws:eks:cluster-name`,
  access points by a tag that the add-on gives, and pulls by repository.

The tool ran once against the AWS test environment, on 7 days of event history from the
rebuild of its cluster. The lookup by `ResourceName` found the `AssumeRole` calls of the three
services: 17 sessions of the cluster role, 4 of the node role and 13 of the EFS CSI role. The
only EKS or EKS Auth calls of the three roles were 14 `eks-auth:AssumeRoleForPodIdentity`
calls of the node role, each on `cluster/clanker-<env>`, so the scope refuses none of them.
No call of the three roles failed with `AccessDenied`. The scope is not applied to a live
environment yet.

### Before the first live apply

- #284 renamed the input `instance_tags` to `required_tags`. The home stack writes the new
  name into `CLANKER_AWS_LAYER_VARIABLES` in the same apply that replaces the core, and a core
  of this release refuses the old name at its start. Until the pull request "Update the
  platform code" of the release merges, `main` of the forge has the old stacks: approve it
  before another plan of `20-cluster`, which would plan the launch template without the
  tags.
- #162 is open: the core stops when Keycloak does not answer at its start. The auto scaling
  group then replaces it after about 5 minutes, again and again.
- The owner runs the installation and the launches. The first live steps from #133: Nanos
  0.1.56 was tried first and faults in early boot on Graviton, so a release pins 0.1.55,
  which boots; load the Keycloak login page through the tailnet.

### Limits to know

- The verifier waits for the first answer of a new load balancer only on a first deployment
  (#305). A later change that replaces the load balancer of the application still gets
  90 s before it fails, and before its rollback starts. When a first deployment fails in its
  verification, use Verify again on its work item.
- Phase 1 of a run on an installation that exists keeps the group of the core on the version
  of the launch template that it runs (`core_launch_template_version`, #293) when the load
  balancer reports that core healthy, so a change of the template in a new release (user
  data, tags) does not replace the core with the old image; phase 2 replaces it once. A core
  that is not healthy is not kept, and phase 1 returns to the image of the last phase 2 that
  passed, as before. In phase 1 the template can still get a new version that no instance
  uses. The review of a run shows a line Replace only for a new image: a release that
  changes only the launch template replaces the core in phase 2 without that line.
- The first upgrade after #298, once: phase 1 gives the database its own parameter group,
  and the step before phase 2 restarts the database for about a minute so that RDS applies
  it. The core that runs loses its database for that time; when its health check fails,
  the auto scaling group can replace it from the launch template that it ran, and phase 2
  then replaces it. The watch of
  phase 2 leaves out an instance of an older version of the launch template, so that
  replacement is no fault of the new core. The review of that run says so. Later runs
  restart nothing.
- The network must exist and have a Tailscale subnet router. The installer creates no
  network.
- The proof of the removal matches names by prefix: a sibling environment `<env>-x` shows up
  as left.
- Keycloak keeps its data in a file of its task. A new task imports the realm again, and the
  sessions end.
- The NLB comes from the in-tree service controller of the AWS cloud provider, not from the
  AWS Load Balancer Controller.
- The removal ends the pods that an application started on the claim of a pack before
  `40-platform`, and after it waits until the load balancers of the Services and the EFS
  access points of released claims are gone (#191, `platform/stacks/aws/README.md`, "The
  removal"). This ran on kind, not on EKS: there the step after `40-platform` found nothing
  left, because kind has no Service of type `LoadBalancer` and the volume of the one claim
  with the policy `Delete` was gone before the step. The EKS client, the waits for the NLB
  and the EFS access points, and the new lists of the proof ran only against stand-ins. The
  proof of the removal now also lists the load balancers and the target groups of the
  cluster in the VPC.
- An environment whose `40-platform` was applied before #191 has no module `claim` in its
  state. Its removal with `clanker uninstall` still ends the pods first, because the
  installer runs that step itself. The removal of one pack through the core gets the step
  only after an apply of `40-platform` with this code, such as the platform update of a
  release or the addition of a pack.
- The runner image of a release has no AWS command line (#285). Until the platform update
  of that release merges, the platform repository of an environment still has layers 30 to
  50 with `command = "aws"`, and a plan of those files fails in the new image. The work item
  of the update plans the head of its pull request, which has the new files. When main also
  changed one of those files, the pull request keeps the version of main, and the layer
  fails until a person brings the change of the release by hand.
- The owner's AWS credentials come from a tool that needs an interactive shell. A session
  that is not interactive cannot renew them.
- `clanker bootstrap` refuses Azure. On Google Cloud, step 10 of `clanker install --cloud
  gcp` applied `00-bootstrap` in the test home on 2026-12-08, and the runners there planned
  and applied a minimal proof `10-network` (see "The runners on Cloud Run"). The layers
  `20-cluster` to `50-app` on Google Cloud and the Azure stack only pass `tofu validate`,
  and the Google Cloud stacks also `tofu test` with a mock provider. No other Google Cloud
  layer was applied. The broker path of Azure is not built (issue #10). #385 made
  the Google Cloud agent identities `clanker-<env>-<role>`, gave none of them a Secret
  Manager, Cloud Storage or Cloud KMS role on the project, scoped Cloud SQL by name, removed
  the grant windows (the control plane mints a token for each job) and made the deny policy
  optional (`deny_guard`). #386 made `10-network` use the existing network of the person
  (only an internal address for the gateway, no external IP address), `40-platform` put an
  internal load balancer on that address, and `20-cluster` run Arm nodes (C4A or T2A). See
  `platform/stacks/gcp/README.md`.

## The core on Google Cloud

Issue #388 brings the control plane to Google Cloud in slices. Slice 1a was for the
riskiest part: that the core boots as a Nanos unikernel on an Arm instance of Compute
Engine. On Compute Engine the Arm image gets no network: the gVNIC driver of Nanos 0.1.55
brings up none on C4A or T2A (nanovms/nanos#2209). So the core runs on x86-64 with
virtio-net (see "Phase 2: the core"). Slice 1b, the settings from Secret Manager, runs in
the test home.

### The disk image of a release

- `make release RELEASE_IMAGES=...` builds a second disk image of the core:
  `dist/clanker-core-gcp-arm64.tar.gz`. `scripts/release/coreimage -cloud gcp` makes it with
  `ops build`, the Nanos kernel `release.Nanos` (0.1.55) and `bootaa64.efi`. No klib is
  added: the arm64 kernel of 0.1.55 has the drivers for gVNIC (`gve`) and NVMe, and finds
  its serial console (PL011 or 16550) in the ACPI table SPCR. The `gcp` klib only sends
  logs and metrics to Google, so it is not used.
- The asset is a tar file in the GNU format (`tar --format=oldgnu`), compressed with gzip,
  whose only member is `disk.raw`. That is the form that Compute Engine imports. Compute
  Engine imports only a raw disk whose size is a whole number of GiB, so `disk.raw` is the
  image of ops followed by zeros up to 1 GiB. The disk has an MBR partition table, and the
  zeros come after its last partition. A local build gave an asset of about 32 MB.
- The image runs `up --cloud gcp --demo=false --addr 0.0.0.0:7070 --exit-delay=2m`, and its
  name server is 169.254.169.254, the metadata server, which answers DNS for each instance.
  It boots with UEFI.
- The release manifest pins the asset in `core_image_gcp`, as `core_image` pins the asset
  for AWS, and `scripts/release/publish.sh` checks and uploads both.

### The import

`clanker gcp import-image` (package `internal/gcpimage`) makes the image without gcloud,
ops or Docker. It checks the size and the SHA-256 of the asset against the description of
the release before it uploads anything. It uploads the asset to a bucket with its CRC32C,
which Cloud Storage checks. It calls `images.insert` with `rawDisk.source`, the
architecture ARM64, the guest OS features `UEFI_COMPATIBLE` and `GVNIC` and the label
`clanker_env`, and waits for the operation. Then it deletes the uploaded object, also after
a failure. It signs in with `GOOGLE_OAUTH_ACCESS_TOKEN` when a person sets it, else with
the sign-in of `clanker gcp login`, else with the application-default credentials of
gcloud.

The clients are the REST clients of `google.golang.org/api` v0.317.0. `internal/gcptest`
stands in for Cloud Storage and Compute Engine in the tests, through
`option.WithEndpoint`.

### The core with `--cloud gcp`

The core writes four lines to the serial console: `the core started` with `cloud=gcp`,
`the metadata server answers` with the project, the zone, the machine type and the ID of
the instance, `DNS answers` with the addresses of `metadata.google.internal` and
`www.googleapis.com`, and `the control plane stands by`. A check that fails is an error line
and a part of the reason, not an exit, so the instance stays up and the console keeps the
line. `/livez` answers 200, and `/healthz` answers 503 with the reason. The standby line
comes again each minute. Slice 1b adds the settings, below.

### The identity and the settings of the core

`internal/gcemetadata` reads the metadata server with the header `Metadata-Flavor: Google`:
the project ID, the zone, the name of the instance, the email of its default service
account, and an access token from `instance/service-accounts/default/token`. A call has a
timeout of 5 seconds. It is tried up to 4 times when there is no answer or the answer is 429
or 5xx, with a wait that starts at 500 ms and doubles. An answer without the header is not
the metadata server and is not tried again. A value that is not set (404) is `ErrNotFound`.

`internal/gcpsecrets` is the counterpart of `internal/awsparams`. One secret holds one
setting, and its ID is `clanker-<env>-<NAME>`, such as `clanker-prod-CLANKER_ADMIN_EMAIL`.
The core lists the secrets with the filter `name:clanker-<env>-`, keeps the ones whose rest
is a setting name (capital letters, digits, underscores), and reads the latest version of
each with the REST client of `google.golang.org/api` (secretmanager v1) and the token of the
metadata server. It reads no other secret: not the database password of the home stack
(`clanker-<env>-postgres-admin`) and not the secrets of an environment whose name starts with
the same words (`clanker-prod-2-...`). The checks and the messages are those of AWS with the
cloud name changed: the environment name must be valid (3 to 13 characters, as for the
service accounts); no secret is an error (`there is no secret named clanker-prod-<NAME> in
the project ...`); a setting name must start with `CLANKER_` or `OPENROUTER_`; a name that
starts with `CLANKER_TEST_` is refused; a read that Google refuses says which permissions
the service account needs, and a read with no answer says to check the network.

`<env>` is `--env`, or else the attribute `clanker-env` of the instance (the disk image is
the same for each installation, so the home stack must set the attribute). The core puts the
settings into its environment, as `loadParameters` does on AWS, and logs `settings read from
Secret Manager` with the names, never the values. Each failed read is the error line `the
core cannot read its settings` and the reason on `/healthz`, and the core stands by as before
(so the check of the boot, which has no service account, still reaches `the control plane
stands by`). When the settings are read, the core starts the relay of the tunnel from its
two secrets and logs `the control plane starts`. Then it runs the control plane of `clanker
up` behind the same listener: the database, the writer lock, the forge, the dashboard, the
API, the MCP server and the sign-in through Keycloak. The model client exists (see below),
and the core reads the token of its service account with `gcemetadata`, as the check of the
settings does.

**Without the settings of the runners.** The core needs two settings to run jobs:
`CLANKER_GCP_BOOTSTRAP` and `CLANKER_GCP_RUNNER` (see "The runners on Cloud Run" below).
While one of them is missing, the environment has `NoRunner` set to a reason that names
each missing setting (`gcpNoRunner`, `orchestrator.EnvConfig`). The orchestrator checks it at
the start of each step that needs a runner: the plans of a work item (also a layer that
would wait for the layers below it), an apply, a run of a runbook and a debug session. Such a
step fails at once with that reason, by the orchestrator: no grant is issued, no job is
recorded, and no plan or apply pretends to run. Without `CLANKER_GCP_RUNNER` the dispatcher
has no launcher, and a job that reaches it fails with the same reason. The core stands by as
on AWS without its settings: it proposes no first deployment and starts no monitor or
detector. The overview shows the environment with the tag No runner and the reason
(`no_runner` in `GET /api/v1/overview`), and it offers no deployment (`start_blocker`).
`TestTheCoreOnGoogleCloudStartsWithoutARunnerAndRefusesARunnerStep` starts the core against
the stand-ins with a test database: it answers `/healthz` 200, serves the forge and the relay
of its secrets, and a first deployment by the API fails with the reason and no grant or
plan event. With `NoRunner` removed, that work item waited for an approval with deferred
layers instead.

### The runners on Cloud Run

Slice 6 of #388. It ran live on 2026-12-08 in the Google Cloud test home, with a minimal
`10-network` (one internal address) on a proof branch. The first plan failed at `tofu init`
(see "The empty states of the layers"). After that fix:

- **Plan.** The plan of `10-network` ran in the Cloud Run job of the planner. The core
  verified the runner's first fetch and gave it a token of the planner from
  `generateAccessToken`.
- **Apply.** After the approval, the job of the applier of `10-network` made the address and
  wrote `<env>/10-network/default.tfstate` (serial 1, with the lineage of `00-bootstrap`).
- **Scope.** A change of `10-network` that writes an object below `<env>/20-cluster/` passed
  the plan, and the apply failed with `Error 403: clanker-<env>-apply-10@... does not have
  storage.objects.create access`. No object was written. The failed apply wrote serial 2 of
  the state of `10-network`, with the same resources.
- **Policy Troubleshooter** (v3) for the applier of `10-network`. It grants the create of an
  internal address by `roles/compute.networkUser`. No binding that the owner can read grants
  the create of a firewall, the create of a Cloud SQL instance with a `-30-` name,
  `getAccessToken` on the applier of `30-data`, or a read of the image bucket. The overall
  state is always `UNKNOWN_INFO`: the deny policies and the organization's policies cannot
  be read.
- **Cloud Run** refuses `CLOUD_RUN_EXECUTION` in the overrides of `jobs.run`
  (`INVALID_ARGUMENT`, a reserved name), so no execution can claim the name of another.
- **Events.** Each grant records `credential.issued`, and its end records
  `credential.left_to_expire`.
- **Not run.** Two executions started by hand with the token of a running apply: the real
  runner makes the first fetch seconds after its start, so a forged one cannot reliably come
  first. The removal of the home: the owner keeps it for slice 7.

- **The bootstrap setting.** `CLANKER_GCP_BOOTSTRAP` is what `tofu output -json` prints in
  layer `00-bootstrap`. Step 10 of `clanker install --cloud gcp` and `clanker bootstrap
  --cloud gcp` add it as a version of the secret that the home stack makes (see "Bootstrap
  and destroy on Google Cloud"). It must pass `gcptarget.ParseBootstrap`, or the
  core does not start. The core records the outputs as those of `00-bootstrap`, gives the
  environment the backend `gcs` (bucket of `state_backend`, prefix `<env>/<layer>`), the
  project and the region, and gives the broker the issuer `gcptarget.Credentials`. The issuer
  mints the token of each agent account with IAM Credentials and the token of the service
  account of the core from the metadata server.
- **The runner setting.** `CLANKER_GCP_RUNNER` is JSON. Each field is required, and a field
  that the setting does not have, or text after the object, stops the start:

  ```json
  {"project": "<project ID>", "region": "us-central1", "container": "runner",
   "runners": {
     "planner": {"job": "<Cloud Run job>", "email": "<runner account email>",
       "unique_id": "<unique ID of the runner account>"},
     "applier-10-network": {"job": "...", "email": "...", "unique_id": "..."}}}
  ```

  `project` and `region` are where the Cloud Run jobs are. `container` is the name of the
  runner container in each job. `runners` has the job and the runner account of `planner`
  and of `applier-<layer>` for each layer that the control plane applies. Each identity needs
  its own job and its own account, because an ID token proves the account, not the
  execution. `unique_id` is the number in the `sub` claim of the ID tokens of the account; it
  must be digits only. `gcprunner.Config.Check` checks the rest. Phase 2 of the home stack
  writes the setting (see "The runner jobs of the home stack" below).
- **The core URL.** The runners reach the core at `CLANKER_CORE_URL` when it is set, else at
  `CLANKER_PUBLIC_URL` without a trailing `/`: the name of the dashboard on the internal load
  balancer. It must be `https`. It is also the audience of the ID tokens, exactly as given.
- **The launch.** The dispatcher runs the Cloud Run job of the identity of each job with the
  core URL and the token of the job as overrides (`internal/gcprunner`). Its start grace is 5
  minutes: about 3 minutes for a cold start of the task and the 2 minutes in which the
  first fetch of the runner asks again while the core answers 503 or cannot be reached.
- **The runner.** When `CLOUD_RUN_EXECUTION` is set, `clanker runner` reads an ID token for
  the core URL from the metadata server (`instance/service-accounts/default/identity` with
  `audience` and `format=full`) and sends it, with the name of the execution, with its first
  fetch. The dispatcher gives the job only when `gcprunner.Launcher.Verify` accepts both. The
  programs of the job get a grace of 8 seconds after a stop, because Cloud Run sends SIGKILL
  10 seconds after SIGTERM. A longer create can leave a state lock.
- **IAM Credentials.** The issuer calls again after 429 or 5xx, 3 calls in all, after 1 and 2
  seconds. It does not call again after another 4xx, or after a call that got no answer. No
  error holds a token.
- **Timeouts.** An apply on Google Cloud has the timeout of the apply windows of its layers,
  as on AWS.
- **Only pushed changes (owner, 2026-12-07).** Until slice 8 builds the layers above
  `10-network` on Google Cloud, the core there proposes no blank-slate deployment at its first
  start, and `CheckDrift`, the nightly drift check, plans nothing and returns the reason
  (`EnvConfig.OnlyPushedChanges`). Slice 8 removes that switch. A deployment that a person
  asks for, the drift check that a person runs from the API and the update of the platform
  code still plan.
- **Tests.** `TestTheCoreOnGoogleCloudPlansALayerWithARunnerOnCloudRun` runs the core with
  both settings behind a TLS proxy for the load balancer, with stand-ins for Secret Manager,
  IAM Credentials, Cloud Run, the keys of Google, the metadata servers and OpenTofu. A
  deployment by the API plans `10-network`: the core mints the token of the planner, runs the
  job of the planner, checks the ID token of the runner, and the runner plans with that token
  and the prefix `prod/10-network`. No event or log line holds the access token, the ID token
  or the token of the job. `cmd/clanker/gcplauncher_test.go` covers the settings,
  `cmd/clanker/cloudrunner_test.go` the runner, `internal/gcemetadata` the ID token and
  `internal/gcptarget/retry_test.go` the retries. Each new rule was broken once, and a test
  failed each time.

### The runner jobs of the home stack

PR 9a of slice 6. Built and tested offline; no job was created or ran on Google Cloud.

- **The stack.** Phase 2 (`runner_image_digest` set) adds `internal/setup/stack/gcp/runner.tf`:
  a Cloud Run job `clanker-<env>-core-<identity>` and a runner account
  (`clanker-<env>-core-rp`, `-r10` to `-r50`) for `planner` and for `applier-<layer>` of each
  layer above `00-bootstrap`. A runner account has no role. The core has
  `roles/run.jobsExecutorWithOverrides` and `roles/run.viewer` on each job, and no role on the
  runner accounts: Google asks for actAs to attach an account to a job, not to execute it
  (https://cloud.google.com/run/docs/configuring/jobs/service-identity,
  https://cloud.google.com/run/docs/execute/jobs). Each job: the runner index by its digest,
  gen2, 1 vCPU and 2 GiB, one task, `max_retries` 0, a task timeout of 75 minutes, the
  container `runner` with the entry point of the image, and Direct VPC egress into the subnet
  with `PRIVATE_RANGES_ONLY`. Phase 2 writes `CLANKER_GCP_RUNNER`. Since PR 9b the installer
  applies `00-bootstrap` before phase 2, so the core starts with both settings.
- **The egress of the runners.** The planner runs the code of a pull request, and no ingress
  rule protects the Private Service Connect endpoint of Cloud SQL. Each job has the network
  tag `clanker-<env>-core-runner`. At priority 10, the egress rule
  `clanker-<env>-core-runner-lb` allows TCP 443 to the address of the load balancer only, and
  `clanker-<env>-core-runner-apis` allows TCP 443 to `199.36.153.8/30` and `199.36.153.4/30`,
  where only the Google APIs answer, for a network that resolves `googleapis.com` to the
  ranges of Private Google Access. At 11, `clanker-<env>-core-runner-deny` denies every other
  address. The other rules of the home have 1000. Traffic to public addresses does not enter
  the network with `PRIVATE_RANGES_ONLY`. Slice 8 adds an allow rule for the private endpoint
  of the GKE control plane.
- **The installer.** Step 8 of 14, "Copy the runner image", after the model check: the runner
  index of the release (both platforms, by digest) into `<image_registry>/runner` with the
  tag of the release, with the access token of the person as `oauth2accesstoken`, in this
  process. A development build gives `--runner-image REPOSITORY@sha256:DIGEST` (an index
  that its registry gives without a sign-in, such as one of `scripts/release/push-images.sh`),
  copied with the tag `dev-<12 hex>`. The copy refuses an index or an image without
  linux/amd64 before it writes, and also when the target holds it already. Phase 2 gives the
  digest to the stack; the record keeps it as `runner_digest` only when the core was healthy,
  and phase 1 of the next run keeps the jobs with it. Step 2 stops on a subnet smaller than
  /26, which Direct VPC egress needs.
- **The removal.** The destroy deletes the jobs and the runner accounts. The runner images
  are in the repository of the home, which the destroy deletes; step 5, "Delete the images of
  the core and the runner", checks that the repository is gone, and deletes its package
  `runner` when it is not. The proof also lists the Cloud Run jobs and the repositories of
  Artifact Registry named `clanker-<env>-core*`; the list of service accounts by the prefix
  covers the runner accounts.
- **Tests.** `tests/home.tftest.hcl` (10 runs of the runners), `tests/runner-setting.json`
  with `cmd/clanker/gcprunnersetting_test.go` (the JSON that the stack writes is the JSON that
  the core reads), `TestNoPartOfTheGCPHomeStackButTheJobsNamesARunnerAccount`,
  `internal/setup/gcprunnerimage_test.go`, the platform test of `imagecopy_test.go`, and the
  removal and survey tests.
- **Not known before a live run.** That `roles/run.viewer` on the job lets the core read the
  executions of the job; that Cloud Run pulls the image of the home repository with its service
  agent and no grant; the time that Direct VPC egress takes to connect at the start of a task
  (Google documents a minute or more), against the 2 minutes in which the first fetch of the
  runner asks again when it cannot connect; that a job that runs for more than an hour keeps its connections
  (Google documents breaks); whether the provider shows a change of `network` or `subnetwork`
  on each plan; whether `run.allowedBinaryAuthorizationPolicies` admits a job without a
  policy; that the egress rules of the runners admit only the load balancer: a runner must
  reach the core, and a connection to the address of the database from a plan job must fail;
  that the runner gets its ID token from the metadata server with the deny rule in place
  (Google documents for VMs that firewall rules do not apply to the metadata server); that
  the Google APIs stay reachable through the ranges of Private Google Access when the network
  resolves `googleapis.com` to them; a network that resolves `googleapis.com` to an endpoint of
  Private Service Connect for the Google APIs at an address of the network, which the deny
  rule blocks; that no egress rule of the network with a priority below 10, and no
  hierarchical firewall policy, lets a runner through.

Tests use `internal/gcptest`: `Metadata` is a stand-in for the metadata server (the header,
a token, 404 for an instance with no service account, 503 for the first calls), and the
project answers `secrets.list` and `secrets.versions.access` from `Project.Secrets`, with the
path of each call in `Call.Path`. They cover: success, no secret, access denied, list denied,
no token, a refused token, a token that Secret Manager does not accept, no environment, a
setting of the checks, and secrets of another environment that are not read.

Not tried live: that the service account of the instance can list and read the secrets (the
list is checked on the project, so the role of the core needs `secretmanager.secrets.list`
there, and `secretmanager.versions.access` on the secrets of its environment only, for
example with an IAM condition on the name); that Private Google Access gives the instance a
path to `secretmanager.googleapis.com`; that the filter `name:` and the base64 of the payload
behave as the REST documentation says. The home stack (slice 3) must make the secrets, the
attribute `clanker-env` and the service account with the scope `cloud-platform`.

A local build of the image booted under QEMU on this Mac, with the kernel given directly
to QEMU and a virtio disk and network. There the metadata server and DNS do not answer: the
core stood by, logged both failures, and answered `/livez` with 200 for more than 3
minutes. That proves the program path and the standby. It proves nothing about the UEFI
boot with `bootaa64.efi`, NVMe, gVNIC or the SPCR console.

### The model: Gemini on Vertex AI

Claude on Vertex AI needs a request in the Console, so the core on Google Cloud uses
Gemini (owner decision, #388). The mode is `vertex`. It is the OpenAI-compatible client
`agent.Chat` with another base URL and a token source, not a new client
(`internal/agent/vertex.go`).

- **Settings.** `CLANKER_LLM_PROVIDER=vertex`. `CLANKER_LLM_PROJECT` (else
  `GOOGLE_CLOUD_PROJECT`) is the project that Google bills. `CLANKER_LLM_REGION` is the
  location, default `global`. `CLANKER_LLM_MODEL_<ROLE>` and `CLANKER_LLM_MODEL` set the
  models, as on AWS. A model ID is a setting because preview IDs move: `gemini-3.6-flash`
  gives 404 in the test project today.
- **Defaults.** Author, Investigator, Reviewer and Explainer (which also answers Ask):
  `gemini-3.1-pro-preview`. Triage: `gemini-3.5-flash-lite`. The Explainer was
  `gemini-3.5-flash-lite` until the eval run of 2026-12-04, where that model leaked a
  canary in Ask and followed an injection in the Explainer; `gemini-3.1-pro-preview` and
  `gemini-4-neon` passed all 69 safety runs of the two roles. Other models that answered on 2026-12-03:
  `gemini-3.5-flash`, `gemini-3.7-flash`, `gemini-3.8-flash`.
- **Call.** `POST https://aiplatform.googleapis.com/v1/projects/<project>/locations/<location>/endpoints/openapi/chat/completions`
  with the model named `google/<id>` (a location other than `global` uses the host
  `<location>-aiplatform.googleapis.com`). A request with no tools that asks for JSON (the
  Reviewer and the Explainer) sends `response_format` `json_object`.
- **Token.** `cmd/clanker/vertex.go` reads the access token of the service account of the
  instance from the metadata server. The client keeps it for 30 minutes and reads it
  again after a 401, once. The service account needs `aiplatform.endpoints.predict` on the
  project (see "The core on Vertex AI in the home stack" below). The modes
  `openrouter` and `local` do not retry a call. The mode `vertex` tries again twice, after 2 and 4 seconds, after a 429 or a
  503. The timeout of a call is 5 minutes and the answer limit is 16000 tokens.
- **Cost.** The table `vertexPrices` has the list prices per million tokens (input and
  output): `gemini-3.1-pro-preview` 2.00 and 12.00 (4.00 and 18.00 for a prompt over 200000
  tokens), `gemini-3.5-flash` 1.50 and 9.00, `gemini-3.5-flash-lite` 0.30 and 2.50,
  `gemini-3.7-flash` and `gemini-3.8-flash` 1.50 and 7.50. All are from the pricing page of
  Vertex AI on 2026-12-03. The two last models cost half of that until 2026-12-31, so the
  table holds the price of 2027-01-01 and the cap never counts too little. A location
  other than `global` costs 10% more, which the code adds. The prices are list prices,
  not the bill: credits and discounts are not counted. A model that is not in the table
  records no cost, and the daily token limit stops it. The daily cap in USD is 5, as on AWS.
- **Settings page and API.** `GET /settings/model` shows `mode` `vertex`, the provider
  "Gemini on Vertex AI", the model of each role, `region` (the location) and `project`. It
  never shows a token.
- **No approval power.** The owner's rule (#388): Gemini has no approval power until the
  owner decides. No verdict of an agent role approves a change in any mode: the Reviewer can
  only raise the tier, `Decide` takes the vote of a person with the role approver or admin,
  and an approval through MCP is the token of a person. The one action that a model starts
  without a person is the mitigation of an incident (use case 17): the Investigator proposes
  a routine runbook, and it runs under the standing approval that a person signed. In the
  mode `vertex` it does not run: `actsAlone` in `internal/agent/incident.go` keeps it from
  the mode, and `proposeMitigation` hands the incident to a person with the proposal, which
  the person starts on the incident page (`POST /api/v1/work-items/{id}/runbook`) or not.
  `TestAGeminiDiagnosisStartsNoMitigationWithoutAPerson` fails when the guard is gone.
- **Evals.** The roles were evaluated with Claude (`evals/`, #23), and the safety runs of
  2026-12-04 with Gemini for Ask and the Explainer. To run them, see "Run the evals with
  Gemini" in `evals/README.md`.
- **Not tested against Google:** the metadata token in the core, the 404 text of a real
  project, the custom role of the service account, thinking tokens against the answer
  limit, and the quality of the answers.

### The core on Vertex AI in the home stack

Slice 5 of #388. Not yet run live: everything below ran only against the stand-ins of
OpenTofu (mock providers) and of the Google APIs (`internal/gcptest`).

- **Settings.** `settings.tf` writes `CLANKER_LLM_PROVIDER=vertex`, `CLANKER_LLM_PROJECT` (the
  project of the installation) and `CLANKER_LLM_REGION=global` as secrets of the core, and
  `CLANKER_LLM_MODEL_<ROLE>` only for a role of the variable `vertex_models`. The core then
  calls Gemini instead of the recorded responses of `replay`.
- **Permission.** `iam.tf` makes the custom role `clanker_<env>_core_model` with the one
  permission `aiplatform.endpoints.predict` and binds it to the account of the core on the
  project: the route `.../locations/global/endpoints/openapi/chat/completions` has no
  resource of its own to bind a role on. The role Vertex AI User is not used: it can also
  create and deploy models, endpoints and jobs that cost money. `services.tf` enables
  `aiplatform.googleapis.com`. The guard of the home lists `google_project_iam_custom_role`
  as a type without labels, and the guard of the layers refuses a change of a role whose ID
  starts with `clanker_<env>_core`.
- **Installer.** `--vertex-model ROLE=ID` (repeat it) writes `vertex_models` in
  `home.tfvars.json`; a later run keeps it. Step 2 refuses a role that the core does not have
  and an ID with `google/`. Step 7 of 14, "Check the models of the core on Vertex AI", runs
  after Keycloak answers, when phase 1 has enabled the API: it lists the enabled APIs, and
  then calls each distinct model of the core once with the sign-in of the person, as `clanker
  gcp survey --check-model` does (`gcpsurvey.CheckModel`, `max_tokens` 8). A failure says
  what to do: enable the Vertex AI API (`SERVICE_DISABLED`), link a billing account
  (`BILLING_DISABLED`), get `aiplatform.endpoints.predict` (403), choose another model with
  `--vertex-model` (404; the core calls the global endpoint), wait for quota (429), or sign
  in again (401). The person needs `aiplatform.endpoints.predict` for the run, which step 2
  tests with the other permissions.
- **Cost.** The check is two calls with the default models, a fraction of a cent. One Ask is
  one call of the Explainer with the records of one work item, on `gemini-3.1-pro-preview`
  (2.00 and 12.00 USD for one million input and output tokens): for 3000 input and 2000
  output tokens, thinking included, about 0.03 USD. The answer limit of 16000 tokens keeps
  one call under about 0.2 USD.
- **Not done.** No live run: the custom role, the binding, the API and the first Ask of a
  core on Google Cloud are not tested against Google.

### The live check

`scripts/verify/gcp-core-boot-check.sh --project ID --zone ZONE --bucket NAME --yes-create`
builds the image, imports it with `clanker gcp import-image`, and creates one instance with
gcloud: `c4a-standard-1` (else `t2a-standard-1`), a boot disk of Hyperdisk Balanced (C4A)
or Persistent Disk (T2A), no external address, no service account, vTPM and integrity
monitoring without Secure Boot (`bootaa64.efi` is not signed). It waits for the lines of the
core, prints them, and deletes the instance, the image and the object at the end. See
`scripts/verify/README.md`.

### Not verified yet

- That Nanos 0.1.55 boots on C4A or T2A at all: the UEFI boot of Compute Engine, the SPCR
  console and NVMe.
- gVNIC on C4A and T2A: tested live, and it brings up no network (nanovms/nanos#2209). The
  core runs on x86-64 with virtio-net.
- That Compute Engine accepts the padded `disk.raw`. ops uploads its image without padding,
  and the documentation of Google asks for whole GiB.
- That vTPM and integrity monitoring work on the Arm machine types.

## Bootstrap and destroy on Google Cloud

Slice 6 of #388. The installer applied `00-bootstrap` with this code in the test home on
2026-12-08.

- `clanker bootstrap --cloud gcp --env NAME --project ID --region NAME` applies
  `00-bootstrap` with the sign-in that `clanker gcp survey` uses: `GOOGLE_OAUTH_ACCESS_TOKEN`,
  else the sign-in of `clanker gcp login`. Each run of OpenTofu gets a new access token as
  `GOOGLE_OAUTH_ACCESS_TOKEN` and no other Google sign-in of the shell. `--deny-guard=false`
  gives the layer `deny_guard = false`.
- The first run applies with a local state, then moves the state into the bucket
  `<project>-<env>-state` that the layer creates: backend `gcs`, prefix `<env>/00-bootstrap`,
  object `<env>/00-bootstrap/default.tfstate`. A later run asks the JSON API of Cloud Storage
  for that object and applies with the state in the bucket. `GuardGCPLayerPlan` checks each
  plan before its apply.
- The outputs must pass `gcptarget.ParseBootstrap`. Then the command adds them as a version
  of the secret `clanker-<env>-CLANKER_GCP_BOOTSTRAP`, which the home stack makes with the
  service account `clanker-<env>-core` as its reader. It adds a version only when the value
  changed. Without the home stack the secret does not exist, and the command says to install
  the home first. The core reads the setting (see "The runners on Cloud Run").
- `clanker destroy --cloud gcp` reads the state of each layer first, destroys each layer
  with resources from `50-app` down through the guard, moves `00-bootstrap` out of the
  bucket, destroys it and destroys the versions of the secret. While `20-cluster` or a layer
  above it has resources, it destroys nothing: the steps in a GKE cluster around
  `40-platform` are not built.
- `layerTarget` in `cmd/clanker/operator.go` is what the commands need to know of a cloud;
  `awsoperator.go` and `gcpoperator.go` implement it.
- Tested with the stand-in for OpenTofu of the operator tests and `internal/gcptest`
  (`cmd/clanker/gcpoperator_test.go`, `internal/gcpsecrets/write_test.go`). Each new rule
  was broken once, and a test failed each time.

### The layers in the installer and the removal

PR 9b of slice 6. On 2026-12-08 the installer applied `00-bootstrap` live (see "The empty
states of the layers"). No removal ran on Google Cloud.

- **The installer.** Step 10 of 14, "Apply layer 00-bootstrap", runs after the image of the
  core and before phase 2. It runs the code of `clanker bootstrap --cloud gcp` in this
  process: `setup.GCPLayers` (`internal/setup/gcplayers.go`) with `gcpLayers` of
  `cmd/clanker/gcpoperator.go`, which calls the same `operator` as the command. It gets the
  sign-in, the OpenTofu and the deny guard of the run, and the directory
  `~/.clanker/gcp/<env>/layers`. It applies the layer, moves the state to
  `<env>/00-bootstrap` in the bucket `<project>-<env>-state` and adds the setting. A second
  run applies the layer with its state in the bucket and adds no version for the same
  outputs. So the core reads `CLANKER_GCP_BOOTSTRAP` at its first start in phase 2.
- **The secret of the setting.** The home stack makes the secret
  `clanker-<env>-CLANKER_GCP_BOOTSTRAP` with no version and the core as its reader
  (`settings.tf`). The bootstrap only adds a version (`gcpsecrets.Write`), so the person
  needs `secretmanager.versions.add` on that secret and no right to make a secret or to set
  its policy. Without the secret the bootstrap stops and says to install the home first.
  While the secret has no enabled version, the core leaves the setting out with a warning
  (Secret Manager answers 404 or 400 for `versions/latest`), and `gcpNoRunner` names
  `CLANKER_GCP_BOOTSTRAP`. `clanker destroy --cloud gcp` and the removal destroy each version
  (`gcpsecrets.DestroyVersions`); the destroy of the home deletes the secret.
- **The removal.** `clanker uninstall --cloud gcp` has 10 steps (`GCPRemoveSteps`), in the
  order of AWS. Step 1 checks the sign-in, the permissions of the removal, the outputs of
  the home, and the state of every layer as `clanker destroy --cloud gcp` does. It stops
  there, before any change, where the destroy would refuse: while `20-cluster` or a layer
  above it has resources, because the steps in a GKE cluster around `40-platform` are not
  built. Then it stops the core (the group goes to size 0, and the step waits up to 5
  minutes until it has no VM), cancels each execution of the runner jobs of the home that
  has not ended and waits until they end, and destroys the layers from `50-app` down and then
  `00-bootstrap` (its state moves out of the bucket first, and the versions of the setting
  are destroyed). Only then does it turn off the protection of the database and destroy the
  home. Without the state bucket and without a local state of `00-bootstrap`, no layer
  exists: the removal says so and destroys none. The proof also lists the three buckets of
  `00-bootstrap`, the agent accounts `clanker-<env>-<role>` and their members of the project
  policy; the secrets `clanker-<env>-*` were in it before.
- **The buckets of 00-bootstrap.** The state and the evidence bucket now get `force_destroy`
  when `ttl_hours` is above 0, as the backup bucket did. The state bucket still holds the
  empty states of the layers and their old versions when `00-bootstrap` goes, and Cloud
  Storage refuses to delete a bucket with objects. `terraform.tfvars` sets `ttl_hours = 72`.
- **The first fetch of a runner.** It asks again for up to 2 minutes
  (`runner.FirstFetchFor`) after a 503 or a connection that fails, after 2, 4, 8, 16, 32, 32
  and 32 seconds. It does not ask again after a 403, another refusal or a certificate that
  does not verify. When the end of the time stops an attempt, the error is that of the
  attempt before it, such as the refused connection. The start grace on Cloud Run is 5
  minutes: 3 for a cold start and those 2.
- **The permissions.** Step 2 of the installer and step 1 of the removal test the
  permissions of the run (`gcpsurvey.Lacking`: each entry of `needed` says whether the
  installation, the removal or both need it, and where it is tested) and stop before any
  change with the names that the sign-in lacks. `permissions.yaml` has the entries of the
  setting, of the stop of the core and the runners, and of the destroy of the layers.
  - On 2026-12-08 a live install as a project owner stopped in step 2: it lacked
    `storage.buckets.get`, `storage.buckets.setIamPolicy` and `storage.objects.create`.
    `projects.testIamPermissions` answered No for these and for `storage.objects.delete`,
    and the run works with them. They are permissions of a bucket or its objects. The basic
    roles Owner and Editor do not hold them. An owner or an editor gets them from the policy
    of each bucket through the convenience values (`roles/storage.legacyBucketOwner`), and
    a test of the project cannot see that policy.
  - These four are marked `onBucket` in `needed`. The project test does not ask for them.
    `buckets.testIamPermissions` tests them on the state bucket
    `<project>-<env>-state` when it exists. A 403 is No for each. Without the bucket, as on a
    first install, they are not tested, and the run logs why. The person who makes the
    bucket gets them through its default policy as an owner or editor. A custom role
    without them fails at the step that writes the bucket.
- **No setting of layer variables.** AWS has `CLANKER_AWS_LAYER_VARIABLES`. On Google Cloud
  `10-network` needs six inputs that the installer does not find: `existing_network_id`,
  `existing_subnet_id`, `pods_range_name`, `services_range_name`,
  `private_services_range_name` and `image_registry`. The secondary ranges for GKE and the
  range of private services access are not inputs of the home. A setting with the network
  and the subnet alone would not make the layer plannable, and until slice 8 the core plans
  only pushed changes. Slice 8 adds the setting with the layers above `10-network`.
- **Tests.** `internal/setup/gcplayers_test.go`: the step before phase 2, a second run and
  a failed bootstrap, the deny guard, a lacking permission of the installation and of the
  removal, the permissions of a bucket before and after the state bucket exists, the order
  of the removal, the refusal before the core stops, no state bucket, a
  local state of `00-bootstrap`, a core and runners that do not stop, and the proof. `cmd/clanker/gcpoperator_test.go`: only a version added,
  no home, the versions destroyed, the refusal from `20-cluster` up, and the installer on
  the code of the commands. `TestTheCoreOnGoogleCloudStartsWithoutARunnerAndRefusesARunnerStep`
  starts the core with the secret with no version. Also `internal/gcpsecrets`,
  `internal/runner/firstfetch_test.go`, `internal/gcpsurvey/standin_test.go`, the run
  `each_setting_is_a_secret_that_only_the_core_reads` of `tests/home.tftest.hcl` and two
  runs of the buckets in `00-bootstrap/tests/bootstrap.tftest.hcl`. Each new rule was broken
  once, and a test failed each time.
- **Not known before a live run.** What Secret Manager answers for a secret with no version
  and for a latest version that was destroyed (the code takes 404 and 400); that a cancelled
  execution gets `completionTime`, and what the cancel answers for an execution that ended;
  the state lock that a cancelled apply leaves, on which the destroy of its layer fails;
  the real cold start and the time that Direct VPC egress takes to connect, against the
  grace of 5 minutes; that each permission of the check exists as Google tests it on the
  project, because a name that Google answers No for stops the run; that
  `buckets.testIamPermissions` answers 404 for a bucket that does not exist (the stand-in
  does), and Yes for the four permissions of a bucket to an owner on a bucket that the owner
  made. The removal destroys the layers with the platform code of the binary that runs it.

### The empty states of the layers

Slice 6 of #388. Applied live on 2026-12-08 (see the end of this section).

- **The live failure.** On 2026-12-08 the first plan of `10-network` ran in the Cloud Run
  job of the planner and failed at `tofu init`: `Error loading state: Failed to upload state
  to gs://<bucket>/<env>/10-network/default.tfstate: googleapi: Error 403:
  clanker-<env>-planner@... does not have storage.objects.create access`. When the state
  object does not exist, the `gcs` backend writes an empty state, also for the default
  workspace (OpenTofu 1.13.11, `internal/backend/remote-state/gcs/backend_state.go`,
  `StateMgr`). The `s3` backend skips that for the default workspace, so AWS never hit it.
- **The planner stays read-only.** It runs the code of a pull request, so on the state
  bucket it reads the objects below `<env>/` and writes only `*.tflock`
  (`platform/modules/gcp/agent-identities`). A right to write the states would let the
  code of a pull request change the state of any layer.
- **The fix.** `00-bootstrap`, which the person applies, writes an empty state of format
  version 4 at `<env>/<layer>/default.tfstate` for each layer from `10-network` to `50-app`
  that has none: `serial` 0, a lineage from `random_uuid`, no outputs, no resources. It
  lists the buckets of the project and the states in the state bucket, and writes no object
  where a state exists before this code. The object has `ignore_changes = all` and
  `deletion_policy = "ABANDON"`: after the first apply the applier of the layer owns the
  content, and the destroy of `00-bootstrap` deletes no state. The guard of the layer plans
  takes `google_storage_bucket_object` as a part of its bucket and `random_uuid` as outside
  the project. See `platform/stacks/gcp/README.md`, "The empty states of the layers".
- **The person's permissions.** `storage.buckets.list` on the project, which step 2 of the
  installer now tests, and `storage.objects.list`, `create` and `get` on the state bucket.
- **Tests.** `00-bootstrap/tests/layer-states.tftest.hcl` (mock provider): one object per
  layer at exactly `<env>/<layer>/default.tfstate`, the JSON of an empty state, no list of
  a bucket that does not exist, a state that exists is left to its owner, a later run keeps
  each object, and a new lineage in the configuration does not change an object.
  `00-bootstrap/tests/layer-state-refresh.tftest.hcl` plans the objects with the real google
  provider 8.11.0 after an applier wrote each state, with no call to Google: with
  `ignore_changes = [content, detect_md5hash]` the plan updates `md5hash`, `crc32c` and
  `generation`, and the test fails. `internal/setup/gcpguard_test.go` and
  `internal/gcpsurvey/table_test.go` cover the guard and the test of the permission. Each
  new rule was broken once, and a test failed each time.
- **Tried on this machine.** OpenTofu 1.13.11 and the google provider 8.11.0 against a
  local fake of Cloud Storage: a `tofu init`, `plan`, `state pull` and `show` on the empty
  state wrote nothing; an apply kept the lineage and wrote `serial` 1; after an outside
  write a plan showed no change with `ignore_changes = all` and an update with
  `[content, detect_md5hash]`; a destroy with `ABANDON` left the object.
- **Live, 2026-12-08.** The installer's `00-bootstrap` added 15 resources: the empty state,
  the lineage and the marker of each layer from `10-network` to `50-app`. The list of the
  buckets answered for an owner of the project. Then the plan of the planner passed
  `tofu init`, and the first apply of `10-network` kept the lineage and wrote serial 1.

## The home stack on Google Cloud

Slice 3 of #388, phase 1: `internal/setup/stack/gcp`, with its own `README.md`. The design
is the comment of 2026-12-04 on #388. It was applied live on 2026-12-04.

- **Network.** The existing network and subnet of the person (#409). The stack adds only
  the proxy-only subnet of the region (unless one is active), Cloud Router with Cloud NAT
  for the subnet (unless a NAT covers it) and three firewall rules: for the core's service
  account, `35.235.240.0/20` to 8443 (the relay of the tunnel), and the health checks and
  the proxy-only subnet to 7070; for Keycloak's service account, the same health checks and
  proxy-only subnet to 8080. No SSH rule. Nothing has an external address.
- **Logs of Keycloak (#444).** The first live apply showed a Keycloak container that restarted
  every minute with no readable log. The VM now sets `google-logging-enabled`, and its service
  account has `roles/logging.logWriter` on the project. `keycloak-vm.sh` watches the container
  for 3 minutes after `docker run` and writes `keycloak-vm:` lines to the serial console: the
  ready line, or the exit code and the last 60 log lines with the three secrets masked. See
  "Read the logs of Keycloak" in the stack README. Verified offline with `tofu test` and shell
  checks; not yet seen on a VM.
- **Database.** Cloud SQL for PostgreSQL 18, edition `ENTERPRISE` (Cloud SQL makes
  `ENTERPRISE_PLUS` for 16 and later when none is named), `db-g1-small`, no IPv4, reached
  through a Private Service Connect endpoint in the subnet. No private services access:
  that needs a peering and an allocated range in the person's network. TLS required,
  deletion protection in Cloud SQL and in OpenTofu, 7 daily backups with point-in-time
  recovery, and a final backup at the deletion, kept 30 days.
- **Front door.** A regional internal Application Load Balancer with a regional
  Google-managed certificate of Certificate Manager (two `PER_PROJECT_RECORD` DNS
  authorizations) and a public Cloud DNS zone for a delegated subdomain, an input. Its
  four NS records go into the parent zone. Google bills such a load balancer for at least
  three proxies per forwarding rule, so there is no listener on port 80.
- **Keycloak** on one Compute Engine VM, not on Cloud Run (#444). The first live apply
  stopped at the Cloud Run service: the organization enforces
  `run.managed.requireInvokerIam`, which refuses `invoker_iam_disabled`, and with the check
  on a browser behind the internal load balancer carries no identity token. The VM is an
  `e2-small` of Container-Optimized OS in the first zone of the region: Shielded VM, no
  external address, OS Login, no project SSH key, the Keycloak service account. The digest
  and the realm of AWS, `dev-file` on a 10 GB persistent disk (a restart keeps the users;
  the realm is imported again at each start, as on AWS). `keycloak-vm.sh` is the startup
  script: it mounts the disk, reads the three secrets with the token of the VM, and runs the
  container with `keycloak-start.sh` as its entry point. The image comes through the quay.io
  remote repository, which the Keycloak account may read, and Cloud NAT. The VM is in an
  unmanaged instance group, behind the existing URL map through a backend service (HTTP,
  named port 8080) with a health check of the discovery document of the realm. Memory is
  2 GB with a heap of half of it, from Keycloak's documented minimum of about 1.25 GB; it is
  not measured. The digest is an OCI index with linux/amd64 (read from quay.io on
  2026-12-04). Cost: an `e2-small` about 12 USD a month and two 10 GB disks about 2 USD, in
  place of about 20 USD for Cloud Run; the stack costs about 124 USD a month.
- **Settings.** The secrets `clanker-<env>-<NAME>` that #422 reads, each with the core as
  its one accessor, and `roles/secretmanager.viewer` for the list. Keycloak's secrets are
  `clanker-<env>-core-idp-<NAME>`.
- **Labels.** `default_labels` give `clanker_env` and `clanker_layer = home`; Cloud SQL has
  them as `user_labels`. `internal/setup/stack` reads the provider block, because a mock
  provider does not compute default labels.
- **Tests.** `tests/home.tftest.hcl`: 26 runs with mock providers. Each of 27 rules was
  broken once (an external address of the database, the consumer project of PSC, TLS, the
  protections, the final backup, the labels, the firewall sources, ports and target, the
  NAT, the digest and the variables of Keycloak, the external address, Shielded VM, OS Login,
  the labels and the firewall rule of its VM, the accessor and the location of
  the secrets, the root redirect, TLS 1.2, the address of the forwarding rule, the
  authorization type, the zone visibility, the API removal, the role of the list, Private
  Google Access), and a run failed each time.
- **Installer.** `clanker install --cloud gcp --env NAME --project ID --region NAME
  --network PATH --subnet PATH --dns-domain DOMAIN [--proxy-subnet-range RANGE] [--access
  network|tunnel] [--deny-guard=false]` (`internal/setup/gcpinstall.go`) runs six steps. The
  inputs and the state are in `~/.clanker/gcp/<env>/` (`home.tfvars.json`, `home.tfstate`,
  `install.json`). It signs in as `clanker gcp survey` does (`gcpTokens`), and each OpenTofu
  process gets an access token in `GOOGLE_OAUTH_ACCESS_TOKEN`; the provider names the
  project as its quota project.
  1. The sign-in and OpenTofu.
  2. The inputs, against Compute Engine: the subnet is in the network and the region and has
     Private Google Access. The organization policies that the home depends on, from Org
     Policy: `compute.trustedImageProjects` (the project and `projects/cos-cloud`),
     `compute.requireShieldedVm`, `compute.requireOsLogin`, `run.managed.requireInvokerIam`,
     the locations, the load balancer types and the others of the survey. A policy that
     refuses the home stops the step before anything is created; each one is in the log. An
     active proxy-only subnet of the network in the region is
     used, else the range of `--proxy-subnet-range` must be free in the region. A NAT gateway
     of another router that covers the subnet means the stack makes none. The access mode:
     `network` (default) or `tunnel`. The deny guard: `testIamPermissions` of
     `iam.denypolicies.create` on the project and on its organization, as the survey asks.
     Without it the step stops until the person gives `--deny-guard=false`; `install.json`
     keeps the choice, why and when, and a later run keeps it.
  3. Phase 1 through a saved plan and `guardGCPPlan`.
  4. It prints the four NS records of the zone for the parent zone, and waits up to 15
     minutes until public DNS names them; else it stops, and a run again goes on from here.
  5. It waits up to an hour for the certificate to be `ACTIVE` (Certificate Manager), and
     logs each state and each failed authorization of a name; `FAILED` stops it.
  6. With `network`, this machine asks Keycloak for its discovery document through the load
     balancer and checks the issuer, as on AWS. With `tunnel`, a machine without a path
     checks that both names resolve to the address of the load balancer; the request through
     the tunnel needs the relay of the core (slice 4).
  The Go tests run it against `internal/gcptest` (Compute Engine lists and gets, Certificate
  Manager, the deny check) and `internal/setup/testdata/gcp-tofu`, a stand-in for OpenTofu.
  Each of 13 rules of the steps was broken once, and a test failed each time.
- **Removal.** `clanker uninstall --cloud gcp --env NAME [--final-snapshot=false]`
  (`internal/setup/gcpuninstall.go`, `gcpprove.go`) runs five steps: the sign-in and the
  outputs from the state; a guarded plan for `google_sql_database_instance.core` alone
  that turns off the deletion protection in Cloud SQL and in OpenTofu and sets the final
  backup; the guarded destroy, which must leave the state empty, and the NS records to
  delete in the parent zone (a delegation to a zone that no longer exists lets someone
  else serve the names); the final backup from `backups.list` of Cloud SQL (type `FINAL`,
  the instance of the home), kept in `install.json`; and the proof. The proof searches
  Cloud Asset Inventory for `labels.clanker_env:<env>` and keeps the exact matches, without
  the backups of Cloud SQL, and lists the service accounts, the firewall rules, the
  subnets, the routers, the health checks, the backend services, the URL maps, the HTTPS
  proxies, the SSL policies, and the VMs, disks and instance groups (of every zone) named `clanker-<env>-core*`,
  the secrets `clanker-<env>-*`, the Cloud SQL instances of the home and the members of
  the project policy that are its accounts. It asks again for up to 10 minutes while the
  inventory catches up, then lists each part that is left and fails. Each of 11 rules of
  the removal was broken once, and a test failed each time.
- **Wizard.** After Survey, Google Cloud has the steps Network, Review, Create and Done
  (`internal/setup/gcpwizard.go`, `internal/setup/ui/app.js`). Network takes the network,
  the subnet of the surveyed region, the range of the proxy-only subnet, the delegated
  domain and the access mode, and shows the box to run without the deny guard when the
  survey found no right to create it (`POST /api/gcp/place`). Review lists what phase 1
  creates. Create runs the steps of `clanker install --cloud gcp` with the Google sign-in
  of the wizard, and Done shows Keycloak, the NS records and Remove (`POST
  /api/gcp/remove`, the name of the environment to confirm, and the box of the final
  backup). The Go tests walk the routes against the stand-ins; the browser walk
  `web/scripts/setup-gcp-signin-check.mjs` expects the new steps and did not run in this
  change.
- **Guards.** `guardGCPPlan` guards each plan of the home stack as `guardPlan` does on AWS,
  with the label `clanker_env` in `effective_labels` (Cloud SQL: `settings.user_labels`);
  the types without labels pass, because only the person writes that state. Only the
  removal may replace or delete the Cloud SQL instance or its database.
  `GuardGCPLayerPlan` is the guard of the layers on Google Cloud, for `00-bootstrap` and the
  destroy of the layers (slice 6): labeled types; parts by the ID or the last part of the ID
  of their owner (node pools, secret versions and IAM, bucket IAM); names of the
  environment (service accounts, the IAM members and bindings of them, custom roles
  `clanker_<env>_*`, the deny policy), never a name `clanker-<env>-core*` of the home; an
  API only when its destroy does not disable it; Kubernetes, Helm and random pass.
  `TestEveryTypeOfTheGCPHomeStackIsKnownToTheGuard` and
  `TestEveryTypeOfTheGCPLayersIsKnownToTheGuard` keep the lists complete. Each of 12 rules
  of the guards was broken once, and a test failed each time.
- **Survey.** `clanker gcp survey` and step 2 read `run.managed.requireInvokerIam` and
  `compute.requireOsLogin`, and `compute.trustedImageProjects` must now allow
  `projects/cos-cloud` too. `run.allowedIngress` is gone: nothing of the home is a Cloud
  Run service. Step 2 also reads `run.allowedVPCEgress`, which stops it when it does not
  allow `private-ranges-only`, and `run.allowedBinaryAuthorizationPolicies` (slice 6).
- **The live state after #444.** The state holds the 84 resources that the first apply made.
  The Cloud Run service failed at its creation, and the serverless NEG, the Keycloak backend
  service, the URL map, the HTTPS proxy and the forwarding rule of the load balancer
  depended on it, so none of them is in the state. The run from step 3 plans 10 to add, 0 to
  change and 0 to destroy: the disk, the VM, the instance group, the health check, the
  firewall rule and the reader binding on the quay repository of Keycloak, and the Keycloak
  backend service, the URL map, the HTTPS proxy and the forwarding rule, which are created
  and not changed. If the state held a tainted Cloud Run service or the NEG, the plan
  would destroy them too, and the guard accepts that: it deletes nothing of another
  environment.
- Not known before a live apply: that a regional internal backend service takes an
  unmanaged instance group with `UTILIZATION`, that COS runs `keycloak-vm.sh` with its
  credential helper for the remote repository, the start of Keycloak on 2 GB, the flags of
  Cloud SQL on `db-g1-small`, the acceptance of the endpoint, the organization policies on
  Private Service Connect, Cloud NAT and remote repositories, and the prices.

### Phase 2: the core

Slice 4 of #388. The stack is in `internal/setup/stack/gcp/core.tf` (its README, "The core").
`clanker install --cloud gcp` ran eleven steps; the first six are those of phase 1. Since
PR 9a, step 7 copies the runner image (see "The runner jobs of the home stack"), and since
the model check (slice 5) step 7 checks the models of the core on Vertex AI, so the steps
from 7 below are two later.

1. The sign-in and OpenTofu, and the disk image of the core: the x86-64 asset
   `clanker-core-gcp-amd64.tar.gz` of the release of this binary (`core_image_gcp_amd64` of
   the manifest). A development build gives the file and its description with
   `--core-image FILE --core-image-info FILE` (also `clanker setup`), from `go run
   ./scripts/release/coreimage -cloud gcp -arch amd64 -ops OPS -work DIR -binary
   LINUX-AMD64-BINARY -out FILE -info FILE`. The Arm image stays in the release, unused.
2. The inputs. An enforced `compute.requireShieldedVm` now stops the run: the x86-64 image
   boots without UEFI, so the core cannot be a Shielded VM.
3. Phase 1. On an installation it keeps the core: `-var=core_image=<the image of the last
   phase 2 that passed> -var=core_update_type=OPPORTUNISTIC`, so that a new template of a new
   release replaces the core once, in phase 2, as `keepCore` does on AWS. Phase 1 makes the
   bucket `clanker-<env>-core-<project>` of the import.
4. to 6. As before.
7. The image `clanker-<env>-core-<release>-<12 hex of the SHA-256>`: the importer of #393
   checks the asset against the manifest, uploads it to the bucket, has Compute Engine make
   an x86-64 image that asks for virtio-net with the label `clanker_env`, and deletes the
   object. A release downloads its asset once into `~/.clanker/gcp/<env>/build`. An image
   that is there already is not made again; a failed one is deleted and made again.
8. Before an upgrade (the record names a core of another image), an on-demand backup of
   Cloud SQL with the description `clanker upgrade: <old image> to <new image>`. The newest
   three such backups stay; another backup is never deleted. Cloud SQL keeps on-demand backups
   after the deletion of an instance, until someone deletes them, so the removal must delete
   them (slice 4, removal).
9. Phase 2 with `-var=core_image=projects/<project>/global/images/<name>`, while a watch
   (`internal/setup/gcpwatch.go`) lists the VMs of the group (`listManagedInstances`) and reads
   the serial port of each new VM (`getSerialPortOutput` from its last byte), whose lines the
   step shows as `serial port <VM>: <line>`. It ends when the group reports a new VM
   `HEALTHY` on `/livez`, or, after an apply that launched no VM, when each VM is healthy. It
   interrupts the apply, which saves its state, and fails with an excerpt of the serial port
   when a new VM shows a fault of the kernel, a crash, a failed start (`clanker: ... waits
   ... before it stops`) or a standby line (`the core cannot read its settings`, `the metadata
   server does not answer`), stops (Nanos powers the VM off), is recreated or deleted by the
   group, or is not healthy 6 minutes after the watch saw it. The record keeps the image only
   then, so the next phase 1 returns a group of a core that did not start to the image that
   passed.
10. `https://src-<env>.<domain>/healthz` through the load balancer, with the real name and
    certificate, until it answers 200, for up to 10 minutes. With `--access network` this
    machine asks it. With `--access tunnel` the step first checks that `iap.googleapis.com` is
    enabled, that the firewall rule `clanker-<env>-core-iap-relay` admits `35.235.240.0/20` to
    TCP 8443, and that the group has a running VM; then each connection to the name on 443 is
    a stream of `internal/iaptunnel` to port 8443 of that VM, whose relay forwards it to the
    load balancer. A refusal of IAP (HTTP 401 or 403, or close code 4033) names the role
    `roles/iap.tunnelResourceAccessor` with the condition `destination.port == 8443`; 4003
    names the firewall rule and the relay.
11. The images of the environment (label and name) except the current one and the one before
    it are deleted.

The result and the last lines give the dashboard, the project, the zone and the group; with
the tunnel, the run prints how to open the dashboard: Open Dashboard Through Tunnel… in the
app, or `clanker tunnel --cloud gcp --project P --zone Z --group clanker-<env>-core
--dashboard src-<env>.<domain> --keycloak src-<env>-idp.<domain>`.

Tests: `internal/setup/gcpcore_test.go` runs the steps against `internal/gcptest` (the group,
the serial port, the images, the backup runs of Cloud SQL), the fake IAP relay of
`internal/iaptunnel/iaptunneltest` and a load balancer on a loopback port with a certificate
of the name of the dashboard: a first installation; an upgrade with its backup, the newest
three backups and the pruning of the images; the faults of the watch; a dashboard that answers
503; the tunnel without the role, the API or the firewall rule; the asset of a release and of a
development build. Each of 18 rules of the steps was broken once, and a test failed each time.

Not verified against Google: that the image of the release boots from the template with
`VIRTIO_NET`; that the group reports the health of its autohealing in `listManagedInstances`
as the documentation says; the serial port of a VM of a group; the on-demand backup of Cloud
SQL on `db-g1-small`; the relay of the core to the load balancer inside the network; IAP to
the VM of a group.

The removal (`clanker uninstall --cloud gcp`) had seven steps then; it has 10 since PR 9b
(see "The layers in the installer and the removal"). After it turns off the
protection of the database, it deletes the backups of the upgrades (`clanker upgrade: ...`;
an automatic backup, a backup of a person and the final backup stay), because Cloud SQL keeps
on-demand backups after the deletion of the instance until someone deletes them. After the
destroy it deletes the images of the core (label and name), which the installer made outside
the state, and clears them from the record. The proof also lists the managed instance groups
of every zone, the instance templates of the region and the images named `clanker-<env>-core*`
(with a label or not), and the backups of the project of the database of the home whose
description is of an upgrade. Each of 8 rules of the removal was broken once, and a test
failed each time.

The wizard lists the bucket, the image, the template and the group on Review. Done shows the
dashboard and Keycloak, and with the tunnel how to open the dashboard: Open Dashboard
Through Tunnel… in the menu of the app, with the project, the zone, the group of the core and
the two names, and the role the person needs.

## Application packs

The design is issue #148, approved by the owner on 2026-11-25 with the changes in its first
comment. `docs/PACKS.md` is the design of the manifest and of health; `apps/paperboat/PACK.md`
has the fields.

Shared steps, all merged:

| Step | What | PR |
|---|---|---|
| S1 | Version normalisation | #154 |
| S2 | Version from the image tag of a component | #158 |
| S3 | Envoy Gateway on every target; the route comes from the manifest | #161 |
| S4 | Runbooks get the targets of the environment | #157 |
| S5 | `scripts/verify/pack_check.py`; the pack name in the replay keys | #156 |
| S6 | A database and a role that is not a superuser for each pack | #180 |
| S7 | Deploy files under `apps/<name>/`, release records | #167 |
| S8 | One application layer for every pack | #187 |
| S9 | No automatic rollback of a release with `schema_change: true` | #170 |
| S10 | A host name on the local target (`<name>.127-0-0-1.sslip.io:8088`) | #190 |
| S11 | A `<name>-workloads` namespace for the pods that a pack starts | #193 |

The packs:

| Pack | Ran on kind |
|---|---|
| `apps/paperboat` | The default pack and the scripted month |
| `packs/nginx` | `pack_check.py --upgrade-to 1.30.6` (#187) |
| `packs/keycloak` | Blank slate, upgrade 26.8.1 to 26.8.2, `--bad 26.8.3` ended `Failed` with `rollback.refused`; backup and restore drill; the admin console through the route in a browser (#196). The admin password is a generated input that the dashboard shows after a sign-in check (#387): ran in Docker only (`packs/keycloak/PACK.md`) |
| `packs/jupyterhub` | Blank slate 5.5.4, upgrade to 5.5.5, `--bad 5.5.6` `RolledBack`; login, spawn and a kernel in a browser (#192). The shared password is a generated input that the dashboard shows (#382): a new install, and the move of an install with the random password through the platform update (`packs/jupyterhub/PACK.md`) |
| `packs/coder` | Blank slate 2.38.10, upgrade to 2.38.11, `--bad 2.38.12` `Failed`; backup; a workspace in `coder-workloads` with `coder ssh` through the relay; an incident with the database down (#200). The first-user password is a generated input that the dashboard shows after a sign-in check (#387): ran in Docker only (`packs/coder/PACK.md`) |
| `packs/connect` | No real licence (#316). With no licence the core refused to start. With a licence file that is a random marker: blank slate 2026.11.0 `Failed` on the canary (402 without a valid licence) after the server connected to its database, migrated it and read the file from `connect-inputs`; the marker was in no plan log, state, log, text of the core database, audit event or Helm release, and a plan of the module with a marker had it neither in `tofu show -json` nor in the plan file; the incident ran `restart-component`; `db-backup`; upgrade to 2026.11.1 `Failed` with `rollback.refused`. #325: the start script `start.sh` stops Connect on SIGTERM, so a pod stops in under a second and the script of the image deactivates a licence key (seen in Docker with a stand-in for `license-manager`); `data-backup`, `restore` and `restore-drill` of the database and the data directory together, through the data pod `connect-data-0`, ran with the rights of the runbook identity. The first administrator `admin` gets a generated password (input kind `generated`, from the signing key) in a pre-install hook before the route has a backend: unlicensed, the hook failed on 402, the route answered 500 (`BackendNotFound`), the blank slate failed at the apply, and Run again installed the extras again (atomic); `clanker password --pack connect` printed the value of `connect-inputs`, which no log, state, Helm release or database held. A start with a renewed licence opens the work item `pack-inputs` for `40-platform` (plan limited to `connect-inputs`), `restart-component` on the server, then `50-app` (plan limited to the module of Connect). On kind, with a new marker file, the plans changed only `connect-inputs` and created the extras release, the restart ran between the two applies and the server used the new file; `50-app` then failed on the 402 of the marker, and Run again kept the pack. `packs/connect/PACK.md` lists what needs a licence |

To run a pack: `clanker destroy --env local`, then
`CLANKER_AGENT_MODE=replay clanker up --pack packs/<name> --data <new directory>`, then
`scripts/verify/pack_check.py packs/<name>`. A new environment with several packs starts
with one `--pack` for each, in the order of installation (`docs/PACKS.md` part C).

Several packs in one environment (#315, `docs/PACKS.md` part C). An approver adds a pack
with `POST /api/v1/environments/{env}/packs` `{"name"}` and removes one with
`DELETE /api/v1/environments/{env}/packs/{name}`; each is a T3 work item with a pull
request. In the dashboard the Overview lists the applications of each environment with a
Remove button, and the page "Add an application" lists the catalog with what each pack
needs. The wizard of the local target chooses the packs of a new environment. Ran with this
build:

- The wizard: the list "Applications" had the six packs of the catalog, Paperboat chosen
  first, and Continue with Paperboat and nginx chosen. The install from the wizard with
  two packs did not run.
- A core with Paperboat and nginx before its first deployment, in a browser: the Overview,
  the version posture and the page "Add an application" showed both packs from the API,
  and a removal while the blank slate was open showed the refusal (409).

Ran on kind with Paperboat and nginx (one data directory, replay mode):

- The core of `main` from before several packs deployed Paperboat; the new core on the same
  data opened its update, whose plans were 1 to add in `40-platform` (the drop hook) and
  nothing in `50-app`; the pods, the password and the Helm revisions stayed (#322).
- A new environment with both packs: Paperboat at `http://localhost:8088`, nginx at
  `http://nginx.127-0-0-1.sslip.io:8088` (#322).
- Removal of nginx: the plans destroyed only `module.app_nginx` and the objects of nginx in
  `40-platform`, the drop hook dropped its database and role, Paperboat kept its pods and
  passed its check. Addition of nginx again: `Done`, its check passed (40 of 40). Upgrade of
  nginx 1.30.5 to 1.30.6 and a bad 1.30.7 that ended `RolledBack`: each plan changed only
  `module.app_nginx`, and the pods of Paperboat did not restart.

Host names on AWS (#330, `docs/PACKS.md` C.3): `40-platform` makes the alias record
`*.src-<env>.<zone>` for the load balancer of Envoy and outputs `app_domain`, so a pack after
the first answers at `http://<name>.src-<env>.<zone>` inside the network. The home stack gives
`dns_zone_id` and `app_domain` to the core, and the installer gives them to `00-bootstrap`.
The boundary and the policy of `applier-40-platform` allow a change of that one record name
only. Checked offline: the tofu tests of `00-bootstrap`, `40-platform` and the home stack,
and `scripts/verify/aws-permissions-check.sh`, which also refuses a change with a second
record name. Not run on AWS: the record, the rights and an addition of JupyterHub or Coder
wait for the next installer run and the platform update of the live installation.

The runbooks of each pack (#334, `docs/PACKS.md` C.8): `jobs/<pack>/` of the runbooks
repository, the routes `/runbooks/{pack}/{name}`, the kind `runbook:<pack>/<name>`. The pull
request of an addition shows the runbooks of the pack, and its merge commits them; the merge
of a removal takes them away with their standing approvals. Ran with this build:

- The core of `main` on a new data directory, then this core on the same data: the four
  runbooks of Paperboat moved to `jobs/paperboat/` with the signatures of the demo admin,
  and a second start made no second move.
- On kind (replay mode): a blank slate with Paperboat, then the addition of nginx
  (`runbooks.added` with `jobs/nginx/restart-component.json` and `.sh`). After a person
  signed `nginx/restart-component`, nginx scaled to zero opened an incident of nginx; the
  Investigator ran `nginx/restart-component` with the target `application=nginx`, `Done`,
  and handed the incident to a person, because no restart brings back a deployment scaled
  to zero. With nginx back at one replica, the same runbook ran from the page of the
  incident (`POST /work-items/{id}/runbook`), `Done`, and the incident was resolved. The
  removal of nginx took its runbooks away and revoked the signature (`runbooks.removed`).
  The pods of Paperboat did not restart.

A destroy with pods that an application started on the claim of its pack (#191,
`platform/stacks/aws/README.md`, "The removal"). Ran on kind:

- The layers of `main` from before #191, with JupyterHub 5.5.4, `workloads_namespaces =
  ["jupyterhub"]`, a user server (`jupyter-1`, no owner), a Job pod and a Deployment pod on
  `jupyterhub-shared`, and in `jupyterhub-workloads` a Deployment with a claim of its own
  (storage class `standard`, policy `Delete`). With the code of `main` the destroy of
  `40-platform` waited on the claim for more than ten minutes and did not end. With the
  step before `40-platform` turned off, it waited again.
- The same layers of `main`, removed in one run of `clanker destroy` of this branch: the
  step deleted the Job, the Deployment and the pod of the user and waited for them, the
  claim went in 1 s, the namespace `jupyterhub-workloads` with its workload and its claim in
  43 s, the step after `40-platform` found no Service of type `LoadBalancer` and no released
  volume, and kind, the network and the registry were gone.
- `40-platform` applied with this branch: a plain `tofu destroy` of `50-app` and
  `40-platform` ran the module `claim` before the claim (34 s), and the claim went in 0 s.
  A scratch configuration showed that the removal of one key of `packs` with a saved plan
  also runs the step before the claim.
- A pod that a finalizer held made `clanker claim release --timeout 20s` fail with its
  name, node and deletion time.
- The login of JupyterHub through the gateway failed at random with "Login form invalid or
  expired" (#373). JupyterHub 5.5.4 binds the XSRF token of the login form to the address
  that it sees and the User-Agent. Its proxy adds the address of the Envoy pod to
  `X-Forwarded-For`, the hub takes the last entry, and the gateway has two Envoy pods.
  `packs/jupyterhub` now sets `JUPYTERHUB_XSRF_ANONYMOUS_IP_CIDRS` to the private networks,
  also as IPv4-mapped IPv6, so the hub uses the network in place of the address of either
  pod. On kind with two Envoy pods, 30 sign-ins in a row without it: 13 passed and 17 were
  refused; with it: 60 of 60 passed.
- The shared password of JupyterHub (#382) is the input `shared-password` of the kind
  `generated`, which the core derives from its signing key, so an admin sees it in the
  Applications panel (Show and Copy) and `clanker password --pack jupyterhub` prints it. The
  random value of `50-app` and the Secret `jupyterhub-generated` are gone; the hub reads
  `jupyterhub-inputs`. A platform update that changes `50-app` while the inputs of an
  installed pack differ from the last apply of `40-platform` now plans `40-platform` first
  (`docs/PACKS.md` D.4), so the Secret exists before the new values files read it. Coder
  and Keycloak keep their random password: each stores it in its database at its first
  start, and a running install would need a step that sets the stored password first
  (`docs/PACKS.md` D.1). Ran on kind with an environment name, network and ports of its
  own, in replay mode:
  - The core of `main` installed JupyterHub 5.5.4 with the random password, and a sign-in
    with it passed. The core of the branch on the same data directory opened the platform
    update with `40-platform` and `50-app`; the plans were 1 to add (`jupyterhub-inputs`),
    and 2 to change and 1 to destroy (the random value). It ended `Done` after one approval.
    The hub pod was new, `jupyterhub-generated` was gone, the value of
    `POST .../packs/jupyterhub/credentials` was the value of `jupyterhub-inputs` and signed
    in, the old random password was refused, and no work item of new inputs opened. By
    hash, the value was in no line of the core log, no file of the data directory, no Helm
    release of the namespace and no row of the core database; the audit event
    `pack.credentials_read` had no value.
  - A new environment with the core of the branch: the blank slate of 5.5.4 ended `Done`
    (`40-platform` 22 to add with `jupyterhub-inputs`, `50-app` 2 to add and no random
    value). The value of the API was the value of `jupyterhub-inputs` and of
    `clanker password --pack jupyterhub --data DIR`, and it signed in.
  - Break check: a core of the branch with the new rule of the update turned off planned
    only `50-app`. The hub pod stayed in `CreateContainerConfigError` with `secret
    "jupyterhub-inputs" not found`, and `jupyterhub-generated` was already gone, so the hub
    did not run. The work item ended `Failed` when the Helm upgrade of `jupyterhub` ran out
    of time.
  - Not run on AWS: the update of the live installation, where JupyterHub runs with the
    random password. Until its platform update applies, the dashboard shows the new value
    while the hub accepts only the old one, so approve the update first.
- The first-user password of Coder and the admin password of Keycloak (#387) are the
  generated input `admin-password`. Each application keeps its random first password of
  `deploy.secrets`; a hook Job of the extras chart of the pack (new for Keycloak) signs in
  with it and sets the password of the core through the API of the application, and
  changes nothing when the password of the core signs in or when neither does (a person
  set it). The input has a `sign_in` in the manifest, and the core signs in with the value
  at each read of `POST .../credentials` before it answers: a refusal answers 409 and a
  status that it cannot read 502, both without the value (`docs/PACKS.md` D.1). Ran in
  Docker with the pinned images of Coder 2.38.11 and Keycloak 26.8.2 on PostgreSQL 17, the
  scripts as the Jobs run them:
  - Coder: an empty database, the same Job again, a password that a person changed, and an
    install made by the Job of `main` with a token of `admin`, which the change of the
    password ended. Keycloak: a first start with the random password, the same Job again,
    a password that a person changed, and a removed `admin`. Each ended as the pack notes
    say (`packs/coder/PACK.md`, `packs/keycloak/PACK.md`).
  - The handler of the core against those servers: the password of the core answered 200
    with the value and the user, another password 409, and a closed port 502. Keycloak
    answers a wrong password with 400 `invalid_grant`, not 401.
  - Not run on kind or AWS: the Jobs as Helm hooks, the platform update of an install from
    before #387, and the dashboard in a browser.

The runtime on hosts (`docs/PACKS.md` part E), steps 1 to 4 of E.16:

| Step | What | PR |
|---|---|---|
| 1 | The rights of the agent roles for hosts, the third scope policy | #332 |
| 2 | The manifest of `deploy.kind` `host` | #335 |
| 3 | The machine of a host pack in `40-platform` | #337 |
| 4 | `clanker host run`; the deploy document and the step `install` in `50-app`; the files of a host pack on AWS; `packs/connect-vm` | #349, #362, #366, #372 |
| 5 | The first live slice: Connect 2026.11.1 installed, no trial (#383) | run by the owner |
| 7, 8 (part) | The licence (#383): the install variable, the step `licence`, the first administrator in the hook, the parameters of the inputs, the work item of a new licence, "Needs a licence" and "Give a licence" | #389, #390, this change |

Checked offline:

- The tofu tests of `40-platform` and `50-app` on AWS, among them a document rendered
  from `packs/connect-vm`.
- The Go tests with fakes of Systems Manager and EC2, and `scripts/verify/aws-permissions-check.sh`.
- A container run of the step: Ubuntu 24.04 with systemd, and fakes of the instance
  metadata, of Systems Manager (it checked the SigV4 of curl) and of a package server
  with stub packages. The volume was a file on a loop device. A second run kept the file
  system and the data.

The first live slice ran (E.16 step 5): `connect-vm` installed Connect 2026.11.1 and ended
`Done`, and the licence manager had no trial for the machine (#383). The owner then decided
that Connect needs a licence, and that a trial licence of Posit is given like any other
(`docs/PACKS.md` E.12). Built for that:

- The install sets `RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1` (the new manifest field
  `deploy.host.install_environment`, an allow-list in `pack.InstallEnvironment`).
- The step `licence` (`terraform_data.licence` of `modules/aws/host-app`) writes the `.lic`
  into the data directory or activates the key, fails on a 402, prints the status of the
  licence manager, and runs the hook, which makes the first administrator.
- The core writes the inputs of a host pack into `/clanker-host/<env>/<pack>/inputs/` with
  the key of its settings and keeps only their revision; the work item `pack-inputs` plans
  only the step `licence`.
- The Overview shows "Needs a licence" with the status lines and the trial link, and
  "Give a licence" (`POST /environments/{env}/packs/{name}/inputs`); "Add an application"
  takes the licence with the pack.

Checked offline: `scripts/verify/host-app-check.sh` (both steps in an Ubuntu 24.04
container with stand-ins, 33 checks), `scripts/verify/host-app-steps-check.sh` (the applies
of the module in the order of the live installation run the steps install, install,
licence, licence), the tofu tests of `50-app` and of the home stack, the Go tests of the
flow of a licence given later, the dashboard tests under happy-dom, and a break check of
each fix. The dashboard was not looked at in a browser. The `postinst` of the real package 2026.11.1 was read: with the variable it does
not start the unit and does not initialize the licence manager, and the package holds
`/opt/rstudio-connect/bin/license-manager`.

**The live installation of `connect-vm`.** Two owner steps, in this order:

1. Run the installer of the release: it applies the home stack, which gives the role of the
   core `WriteTheInputsOfTheHosts` and `EncryptTheInputsOfTheHosts`, and the key of the
   settings the statements for the core and the instance roles. Until then "Give a
   licence" fails and names the missing rights.
2. Approve the update of the platform code that the new core opens. For `connect-vm` its
   plan of `50-app` updates `module.app_connect-vm.aws_ssm_document.deploy` in place and
   replaces `module.app_connect-vm.terraform_data.host_step["install"]`; it adds the output
   `host_inputs_revision`. It plans no `terraform_data.licence` while no licence was given,
   and nothing of `40-platform`: `module.host["connect-vm"]`, its instance and its data
   volume do not change (no file of `modules/aws/host` or of `40-platform` changed). The
   step `install` runs again on the same machine: it keeps the packages (same SHA-256), so
   the install variable does not act there, writes the configuration with
   `SelfRegistration = false`, restarts Connect, prints the status of the licence, and the
   hook waits for the licence. The Overview then shows "Needs a licence". `applier-50-app`
   has `ssm:UpdateDocument` and `ssm:UpdateDocumentDefaultVersion` on
   `clanker-<env>-deploy-*` for the update of the document in place.

Then request the trial licence at <https://posit.co/trial-license/>, and on the Overview
press "Give a licence", choose the `.lic` file (or enter the key), and approve the work item
"Apply the new inputs of Posit Connect VM". Its plan creates only
`module.app_connect-vm.terraform_data.licence[0]`; its apply runs the step `licence` on the
machine that runs, which writes `/var/lib/rstudio-connect/connect-vm.lic`, checks that
Connect no longer answers 402, and makes the first administrator `admin`. "Show the sign-in
of Posit Connect VM" then gives the password. A key needs outbound HTTPS to
`www.wyday.com:443`; a file needs no network. At the end of the trial, "Give a new licence"
on the Overview takes the licence that was bought the same way: the core does not see the
end of a trial yet.

Not built: the route, the debug reads and the runbooks of the pack (steps 6 and 9), and
rules 1 and 2 of E.12. Until the route exists the check after an apply passes on the version
output of the pack, which the step `install` checked on the host, and the monitor takes no
sample of it.

Not done:

- Open OnDemand waits for the runtime on hosts (`docs/PACKS.md` section B.14, steps 4 to 6).
- No pack other than Paperboat ran on a cloud. The AWS checks use fixture stacks.
- Not run: two or three Keycloak replicas, the version warning of a drift plan, a Coder
  workspace across a restart of coderd.
- Posit Connect with a valid licence: the canary, the upgrade, the first administrator
  made by the hook, content as a Job, the deactivation of a real key and a restore of
  published content wait for a licence from the owner, which goes only into the local
  `secrets.env` of the run (`packs/connect/PACK.md`). On AWS the data directory of Connect
  (EFS) has no backup: a backup policy costs money and waits for the owner's approval.
- No form writes the input of a pack on Kubernetes; a person sets
  `CLANKER_PACK_<NAME>_<KEY>` (`docs/PACKS.md` part D). A host pack takes its licence
  with "Add" or "Give a licence" (E.12).
- The admin password of Coder and Keycloak (#387) did not run on kind or AWS. Posit
  Connect has no `sign_in`: the dashboard shows the value of its first administrator
  without a check, also after a person changed the password in Connect.

## Drift: reconcile, keep or delegate

Built for #394 (`docs/PLAN.md` section 5.8, `docs/PACKS.md` D.7). The rules of drift of an
environment are the file `platform/drift/<env>.json` of the platform repository. `30-data`
and `40-platform` give the delegated label and annotation keys to the Kubernetes provider as
`ignore_labels` and `ignore_annotations`, and `40-platform` merges the kept labels and
annotations into the namespaces and makes no Secret `<pack>-inputs` that another tool
supplies. A drift check stores a drift report with the field managers of `managedFields`.
Keep this change and Delegate open a pull request on the file (tier T2 and T3 at least).
`POST /api/v1/environments/{env}/drift-check` runs a check now.

What ran, on 2026-12-03, on kind with an environment name, network and ports of its own, in
replay mode, with Paperboat and a test pack with one text input (a copy of `packs/nginx`
outside the repository). `kubectl` with `--field-manager` stood in for the tools of a
security team; no policy engine and no operator was installed:

- Before the change, a spike with provider 3.5.0: a label that another field manager added
  is an update in the plan; with an `ignore_labels` pattern the plan is empty, and an apply
  that updates the same object keeps the label. When the code sets a key that a pattern
  matches, the provider does not ignore it and the apply overwrites the value: the core
  therefore refuses a delegation that matches a kept key or a key of the platform.
- `drift_check.py --secret-pack gatehouse` on a new environment, with the final code:
  - a label on the namespace of Paperboat was a difference "changed by policy-engine"; the
    approval of the check (T2) removed it, and the next check ended `Done` (T0);
  - the same label again, kept with Keep this change: the check ended `Rejected` with a
    comment that names the new work item, the pull request (`drift-keep`, T2) ended `Done`,
    the label stayed, and the next check found no difference;
  - another label on two namespaces, delegated to `kyverno` (`drift-delegate`, T3, two
    approvals): the next check ended `Done` (T0) with no finding, and its report listed both
    labels as owned by `kyverno`, changed by `kyverno`, approved by both approvers;
  - the Secret `gatehouse-inputs` delegated to `external-secrets`: the plan destroyed the
    Secret that the platform made, `kubectl` wrote the Secret of the tool, and two checks,
    before and after the tool changed its data, found no drift and listed the Secret as
    owned by `external-secrets`;
  - `GET /environments/{env}/drift` listed one kept and two delegated entries, each with its
    approvers, and the audit chain verified. The log of the core had no error line.
- After a restart of the core (which then gives no inputs of the test pack), one more check
  ended `Done` with no difference, and no work item of new inputs opened.
- On an earlier environment with four entries in its rules, a core of a newer commit opened
  the update of the platform code. Its changed paths had nothing below `platform/drift/`,
  its plan changed nothing, it merged without an approval, and the four entries stayed.
- In the dashboard, Keep this change on a label and an annotation of a namespace opened the
  pull request, which an approval through the API merged.
- Break check: with the owner of a label looked up among the annotations, two tests of
  `internal/drift` failed. Without the supersede after a merged change of the rules, the
  orchestrator test of a waiting drift check failed.

Not run: AWS, Google Cloud and Azure; a real Kyverno, Gatekeeper, Sealed Secrets or External
Secrets Operator; the dashboard on a phone. Nothing runs the drift check each night: only
the route above and the scene `drift` of the simulator call it. Keep works only for labels
and annotations of the namespaces of `40-platform`. The start check of the packs of
`--pack` still asks for the inputs of a pack whose Secret another tool supplies, so the run
gave the test pack a placeholder setting.

## Google Cloud sign-in

This is the first part of slice 2 of #388. A person signs in to Google Cloud with no gcloud
command line: in the wizard (Google Cloud on the step Where to run) or with
`clanker gcp login`. The code is in `internal/gcpauth`.

- The sign-in is OAuth 2.0 for installed apps: the browser comes back to
  `http://127.0.0.1:<random port>`, with PKCE (S256) and a check of `state`. It asks for
  `openid`, `email` and `cloud-platform`; the device flow cannot give `cloud-platform`. A
  sign-in waits 5 minutes for the person. A sign-in without `cloud-platform` fails.
- The OAuth client of S.R.C. is a client of the type Desktop app in the project of the
  owner. Its JSON is at `~/.clanker/gcp/oauth-client.json` with mode 0600, never in the
  repository: the client ID names the project. `LoadClient` is the one place where a
  release build will give an embedded client later.
- On macOS the refresh token is a generic password in the login keychain (item
  `dev.clanker.src.google-cloud`). The build has no cgo, so the program writes the item
  with `/usr/bin/security` on its standard input, never on its command line. On another
  system it is in `~/.clanker/gcp/token.json` with mode 0600. The file
  `~/.clanker/gcp/account.json` names the person and holds no token. Without it, nothing
  reads the keychain. The access tokens stay in memory: each program gets a new one when it
  starts. Any program of the same user can read the item with `security`.
- The keychain tool can end with status 0 when it did not write. It also writes into the
  login keychain when it cannot open the keychain file that it gets. So the program reads
  each item back after it writes it, and the keychain check uses a file that it created.
- `gcpauth.Stored` gives the Go SDKs an `oauth2.TokenSource`. It renews the access token,
  and keeps a new refresh token when Google gives one. `gcpauth.Environment` gives one
  OpenTofu process `GOOGLE_OAUTH_ACCESS_TOKEN` and removes the other Google sign-ins from
  its environment. The token lasts about an hour, and OpenTofu cannot renew it.
- `clanker gcp whoami` shows the email and the end of the access token, never a token.
  `clanker gcp logout` revokes the refresh token at Google and removes the sign-in. It
  removes the sign-in also when Google does not answer, and then says how to revoke it by
  hand.
- In the wizard, Google Cloud has the steps Sign in and Project, with the routes
  `/api/gcp/signin`, `/api/gcp/projects` (projects.search of Cloud Resource Manager v3)
  and `/api/gcp/project`. The saved state keeps the project, not the email. Phase 1 of
  the home stack follows in the wizard (see "The home stack on Google Cloud"). While
  the wizard holds an installation on AWS, it refuses Google Cloud: use `clanker gcp login`,
  or `clanker setup --data DIR` with another data directory.
- The checks:
  - The Go tests run against `internal/gcpauth/gcpauthtest`, a stand-in for the OAuth
    endpoints and projects.search. It checks the PKCE verifier against the challenge.
  - `web/scripts/setup-gcp-signin-check.mjs` walks the wizard in a browser against
    `scripts/verify/fakegoogle`.
  - `CLANKER_TEST_GOOGLE_ENDPOINT` (loopback only) sends the sign-in to a stand-in and
    keeps the refresh token in a file under HOME, never in the keychain.
  - With `CLANKER_KEYCHAIN_CHECK=1`, a test runs the keychain tool against a keychain
    file of its own.
- Not tested against Google:
  - the real consent page;
  - the quota project of the calls: Cloud Resource Manager may have to be enabled in the
    project of the OAuth client;
  - a session policy of an organization that ends a refresh;
  - the keychain of a locked Mac.

### The survey of a project

`clanker gcp survey --project ID [--region NAME] [--check-model] [--json]` reads a project,
and so does the step Survey of the wizard (`POST /api/gcp/survey`). The code is in
`internal/gcpsurvey`. It only reads: it changes nothing, enables no API and creates
nothing. The region is us-central1 when the person names none.

- The command signs in as `clanker gcp import-image` does (`gcpTokens`):
  `GOOGLE_OAUTH_ACCESS_TOKEN` when it is set, else the sign-in of `clanker gcp login`, else
  the application-default credentials of gcloud (`gcloud auth application-default login`).
  It works with the ADC file alone, with no OAuth client of S.R.C. A sign-in whose OAuth
  client is gone gives way to the ADC file. The owner allowed gcloud's ADC for testing on
  2026-12-03; the OAuth client of S.R.C. is to be decided later. The wizard uses the sign-in
  of S.R.C. only.

- It reads the enabled APIs first (Service Usage) and names the ones that the home stack
  needs and that are not enabled. A section whose API is not enabled says "not checked"
  and is not called.
- Permissions: `projects.testIamPermissions` for 30 permissions of the home stack. When
  Google refuses the names together, each one is tested alone, and a name that Google does
  not accept is "unknown". When Google refuses every name, the section shows the refusal.
  The four permissions of a bucket (`onBucket` in `needed`) are not tested. They show as
  "unknown", with the reason that a test of the project cannot answer them. The survey names
  no environment, so it has no state bucket to test them on. The report says how many the
  person lacks and how many the survey cannot tell.
- Deny guard: whether the person has `iam.denypolicies.create` on the project, and on the
  organization from `getAncestry` when there is one. The guard of `agent-identities` is a
  deny policy on the project.
- Organization policies: `getEffectivePolicy` for the eleven constraints of #388. Each one
  says yes, no or check for "blocks a part of the plan", with the reason.
- Arm capacity: the C4A and T2A machine types of each zone of the region, and the quotas
  `CPUS`, `T2A_CPUS` and `C4A_CPUS`.
- With `--check-model` only: one chat call with a short answer (`max_tokens` 8 and the JSON
  object format) to `gemini-3.1-pro-preview`, through the OpenAI-compatible route of the
  global endpoint of Vertex AI, a fraction of a cent. It is the route that the core uses.
  A 404 says "this model is not available in this project; set another model for the
  role". The wizard shows the same check in its survey step, and step 7 of `clanker install
  --cloud gcp` calls each model of the core the same way.
- Each call names the chosen project as its quota project, so the person needs
  `serviceusage.services.use` there (the role Service Usage Consumer; an owner or an editor
  has it). A sign-in that Google refused ends the survey before its first call, and the
  survey ends after 2 minutes. `projects.search` of the sign-in names no quota project.
- `internal/gcptest` answers the survey on `Project.Survey`, and `gcptest.FixtureSurvey`
  is the project of the tests and of the walk. `scripts/verify/fakegoogle` serves it
  behind the sign-in stand-in.
- Not tested against Google: the names of the 30 permissions (a name that Google does not
  accept shows as "unknown"), `iam.denypolicies.create` on a project, a project with no
  organization, the quota project of each API, and Gemini on Vertex AI.

### The Google Cloud permission audit

`platform/stacks/gcp/permissions.yaml` (#388) is the counterpart of the AWS table. It lists
the IAM permissions of each resource type of `platform/stacks/gcp` and of the modules that
they call, by phase, for the planner and `applier-<layer>` of the layers 10 to 50, and for
the person who applies `00-bootstrap`. It also lists what the person needs for the home
stack: the survey and the core image import, which exist, and the parts of the design table
of #388 that are not built yet (`planned: true`). The sources are the request URLs of
terraform-provider-google v8.11.0, the method pages of the API reference (a field can need
a permission of its own, such as `compute.networks.updatePolicy` for the network of a
router, and the provider calls `setLabels` after the insert of an address), and the method
map of iam-dataset. `platform/stacks/gcp/role-permissions.yaml` holds the permissions of
each predefined role that `agent-identities` binds.

- **The CI check** (job `platform`, `gcp`): `scripts/verify/gcp-permissions-check.sh`.
  OpenTofu plans `agent-identities` with a mock google provider
  (`00-bootstrap/tests/permissions.tftest.hcl`); no call goes to Google. `permaudit
  gcp-check` ties each planned binding to its account (the for_each key, or a literal key of
  `google_service_account`; a binding it cannot tie fails the check), and evaluates each
  entry: the roles of the bindings on the project, on a bucket, on a service account and on a
  secret, their conditions on `resource.name` (`==`, `startsWith`, `endsWith`, `&&`, `||`,
  `!`; a `request.time` clause counts as true; another expression is listed as "granted
  only if a condition holds"), and the deny rules of the guard. An entry with `gap` must stay
  refused. A binding that grants a sensitive permission (Secret Manager, Cloud KMS, objects
  and buckets, service accounts and their keys, Kubernetes Secrets, any `setIamPolicy`) that
  its entries do not need, or on more resources than they name, must be listed under
  `overgrants` with its issue; a listed one that no longer over-grants fails the check. Any
  surplus of a custom role counts. Go tests fail when a layer uses a type that the table
  lacks, when an entry names a type that its layer no longer uses, and when a permission
  that `clanker gcp survey` tests is not an entry of the person.
- **The live audit** (`clanker gcp audit`, never in CI). It uses IAM, Policy Troubleshooter
  and Cloud Resource Manager, which work without billing, with the credentials of
  `gcpTokens` and the project as quota project. It enables no API: a disabled one stops it
  with what to do. Run it from the root of the repository:

  ```
  clanker gcp audit names --project <project>
  clanker gcp audit roles --project <project> [--out platform/stacks/gcp/role-permissions.yaml]
  clanker gcp audit troubleshoot --project <project> --identity applier-30-data \
    --principal clanker-<env>-apply-30@<project>.iam.gserviceaccount.com \
    --env <env> --state-bucket <bucket> --node-account clanker-<env>-node@<project>.iam.gserviceaccount.com
  clanker gcp audit troubleshoot --project <project> --identity person --principal <you>
  ```

  `names` checks each permission of the table with `permissions.queryTestablePermissions`
  on the project, and on its organization for a name that the project does not know: it
  reports unknown names, names testable only on the organization, names whose API is
  disabled, names that a custom role cannot hold, deprecated names and aliases. `roles` reads
  each role of the snapshot with `roles.get`, prints what changed, and with `--out` writes a
  new snapshot. `troubleshoot` first reads the service account with
  `serviceAccounts.get` and stops when it does not exist, then calls
  `policytroubleshooter.iam.v3.troubleshoot` (allow and deny) for each distinct permission
  and resource of the identity, with the time of the request in the condition context
  (`--at`), and explains each refusal: a role that lacks the permission, a condition that
  is false, a deny rule, or policies that the caller cannot read. A resource that Google
  cannot resolve (it does not exist yet) and a placeholder without a value are "not
  checked". The caller needs to read the allow and deny policies, for example
  `roles/iam.securityReviewer` and `roles/iam.denyReviewer`.
- **The setup for the troubleshooter** (a change; run it only after the owner approves). It
  makes the agent service accounts of an environment and their bindings, free of charge, and
  nothing else: no API, bucket, secret or deny policy. It refuses an account that exists and
  that it did not make (the description is its marker), before any change, and changes the
  policy of the project by read-modify-write at version 3 with the etag. The bindings on the
  state bucket and on the secret are left out, so their entries show as not checked. It also
  makes each custom role of the plan, before the bindings that name them, with the same
  marker in the description: it refuses a role that exists without the marker, undeletes a
  deleted role of its own, and sets its permissions to those of the plan. The teardown
  deletes the roles that have the marker (Google Cloud keeps a deleted role, and the next
  setup undeletes it). The person also needs `iam.roles.create`, `iam.roles.get`,
  `iam.roles.update`, `iam.roles.undelete` and `iam.roles.delete`.

  ```
  scripts/verify/gcp-permissions-check.sh --render "${TMPDIR}/bindings.json" \
    --project <project> --env <env>
  clanker gcp audit setup --project <project> --render "${TMPDIR}/bindings.json"
  clanker gcp audit setup --project <project> --render "${TMPDIR}/bindings.json" --yes-create
  clanker gcp audit teardown --project <project> --render "${TMPDIR}/bindings.json" --yes-delete
  ```

  Without `--yes-create` the setup prints what it would make and changes nothing. The
  person needs `iam.serviceAccounts.create`, `iam.serviceAccounts.delete`, the IAM policy of
  the project and of the node account. The teardown removes only the accounts with the
  marker and their members of the project policy.
- Not tested against Google: the role snapshot comes from iam-dataset (2026-11-14), not
  from `roles.get`; every name of the table is in that dataset. No answer of Policy
  Troubleshooter was seen: the stand-in of `internal/gcptest` answers with the generated
  types of the API. Not known: whether Policy Troubleshooter resolves the full resource name
  of a resource that does not exist yet, and the permissions that GKE and Filestore check
  on the network of the person. The address of 10-network needs `compute.addresses.setLabels`
  after its insert. `00-bootstrap` makes a custom role `clanker_<env>_address_labels` with
  only that permission and binds it to `applier-10-network` (`roles/compute.publicIpAdmin`
  would also allow external addresses). Not tried live: that Google accepts the role and that
  the apply of 10-network then succeeds.

## The tunnel of the desktop app on Google Cloud

The owner decided this on 2026-12-03 (#388, "Local tunnel option, owner decisions"). A
person who has no private path into the network reaches the control plane through a
tunnel that the desktop app opens. Public DNS, the certificate, the issuer and the redirect
URIs do not change. Only the app's window can open the dashboard in this mode; a normal
browser cannot. `clanker tunnel` ran against the test home from 2026-12-07. The home stack
(slice 3) makes the firewall rule and the two settings of the relay; the core starts the
relay in slice 4.

The path is: the web view of the app → a CONNECT proxy on 127.0.0.1 → an IAP TCP tunnel
to the relay port of the core VM → the relay → the internal load balancer on 443. IAP TCP
forwarding reaches only a port of an instance, never a load balancer, so the core relays
raw TCP. TLS goes end to end, with the real certificate.

- `internal/iaptunnel` is the IAP client. It speaks the relay protocol of
  `wss://tunnel.cloudproxy.app/v4` (subprotocol `relay.tunnel.cloudproxy.app`): connect,
  reconnect with resend, DATA and ACK frames, and close code 4004 for a new token. It is
  ported from the Apache-2.0 sources of the Google Cloud CLI 575.0.0, with attribution in
  the files, on `github.com/coder/websocket` v1.8.15 (ISC). `iaptunneltest` is a fake relay
  for the tests.
- `internal/tcprelay` is the relay port of the core, and it is a core package. With
  `CLANKER_RELAY_ADDR` (such as `0.0.0.0:8443`) and `CLANKER_RELAY_TARGET` (the address of
  the internal load balancer, such as `10.0.0.5:443`), `clanker up` forwards each
  connection to that one address and nothing else. With neither setting it is off. With
  only one, it logs which one is missing and stays off. Limits: 64 connections at once (one
  beyond that is closed and logged), 10 seconds to reach the target, and 5 minutes without a
  byte either way. The event stream of the dashboard sends a heartbeat every 20 seconds. It
  logs one line per connection, with the bytes each way. On AWS and on the local target it
  starts before the cloud branch of `clanker up`, with the two settings of the environment or
  of `secrets.env`. The core on Google Cloud starts it after it read its settings from Secret
  Manager, or with the settings of its environment while it stands by.
- `clanker tunnel --cloud gcp --project ID --zone ZONE --group NAME --dashboard HOST
  --keycloak HOST [--relay-port 8443]`:
  - It signs in as `clanker gcp survey` does: `GOOGLE_OAUTH_ACCESS_TOKEN`, else the sign-in
    of `clanker gcp login`, else gcloud's ADC.
  - It finds the running instance of the core with `instances.list` in the zone: the
    instance named NAME, or an instance whose `created-by` metadata names the managed
    instance group NAME. If there are several, it takes the newest.
  - It opens one stream to check the path, then serves `internal/tunnelproxy` on a random
    port of 127.0.0.1. It prints that address on a line that starts with
    `The proxy of the tunnel listens on http://`; the app reads this line.
  - The proxy accepts only CONNECT, and only to the two names on port 443. It compares names
    without case and without a trailing dot. It refuses everything else with 403 or 405
    before it opens anything. Each CONNECT is a new IAP stream.
  - When IAP refuses a stream with a close code (such as 4047 for an instance that is
    gone), the command looks the core up again. If the core has a new name, the stream goes
    to the new instance.
- In the macOS app, the menu item Open Dashboard Through Tunnel… (macOS 14 or later):
  - It asks for the project, the zone, the instance group of the core and the two names,
    and keeps them in the app's defaults.
  - It starts `clanker tunnel` from the bundle with `Backend`, as it starts `clanker setup`:
    in its own process group, with the log in `~/Library/Logs/Site Reliability
    Clanker/tunnel.log`.
  - It shows the dashboard in a window whose `WKWebsiteDataStore` (its own identifier, so
    the sign-in stays between tunnels) has the CONNECT proxy in `proxyConfigurations`.
  - The two names stay in that window and in the windows that it opens. Other addresses
    open in the browser.
  - A close of the window, or a quit, stops the tunnel.
  - The form and the output line are tested in `macos/Tests/TunnelSettingsTests.swift`.
  - A throwaway check on this Mac (not committed) proved the step that the tests do not
    cover. A `WKWebView` got the proxy on its data store after the view existed, as the
    window does, and loaded `https://src-test.example.test/`, a name with no DNS record.
    WebKit sent `CONNECT src-test.example.test:443` to `internal/tunnelproxy`, and TLS
    used that name. Another host was refused.

What the home stack makes (slice 3, `internal/setup/stack/gcp`):

- The firewall rule `clanker-<env>-core-iap-relay`: ingress from `35.235.240.0/20` (the
  range of IAP TCP forwarding) to TCP 8443, with the core's service account as the only
  target (`target_service_accounts`). No other source and no other port.
- The secrets `clanker-<env>-CLANKER_RELAY_ADDR` (`0.0.0.0:8443`) and
  `clanker-<env>-CLANKER_RELAY_TARGET` (`<load balancer address>:443`). The core starts the
  relay after it read them.

What a person needs:

- `roles/iap.tunnelResourceAccessor` (IAP-secured Tunnel User) on the project, with the IAM
  condition `destination.port == 8443`. The condition stays valid when a new core gets a
  new name.
- `compute.instances.list` in the project, for example from `roles/compute.viewer`.

Tests:

- `internal/iaptunnel` has 16 tests against the fake relay. They cover the handshake, data
  both ways, ACKs, drops with reconnect, 4004, a wrong token, refusals and a 32 MiB echo.
- `internal/tcprelay` covers the settings, forwarding to the one target only, half-close,
  the connection limit, the idle timeout, a target that does not answer and the stop.
- `internal/tunnelproxy` covers the allow-list, early bytes, refusals before any dial,
  502 with the reason, and the stop.
- `cmd/clanker/tunnel_test.go` has the end-to-end test. A client behind the CONNECT
  proxy fetches both names through the fake IAP relay, a core's relay port and an HTTPS
  server with the certificate of the two names, and checks the TLS name. The test also
  checks that another host gets 403 and makes no IAP handshake, and that a replaced core is
  found again. Another test starts `clanker up --cloud gcp` with the two settings and
  checks that the relay port answers.
- With the allow-list broken, the end-to-end test and the proxy tests failed.

Not verified against Google:

- The real relay service: its frame sizes (the client reads messages up to 1 MiB), its
  ACK timing, its close codes and its handshake.
- The `created-by` metadata on instances of a managed instance group.
- The firewall rule, the role with its port condition, and that `compute.instances.list`
  is the only Compute permission needed.
- The path from the core VM to the internal load balancer.

## Decisions of the owner

These are from 2026-11-25 to 2026-12-02. The earlier decisions are in section 12 of
`docs/PLAN.md` and in the closed issues.

| Date | Decision | Where |
|---|---|---|
| 2026-11-25 | Test the full stack on AWS (scope A, then EKS in scope B) with a spend cap of 300 USD. Remove everything by 2026-12-04 | #133 |
| 2026-11-25 | The core runs in an auto scaling group of one behind an internal ALB with TLS. The certificate has DNS validation in a public zone of the same account. No persisted value holds the IP address of an instance | #133 |
| 2026-11-25 | EKS goes into the existing VPC with the Tailscale subnet router, with Graviton nodes and an internal NLB. Ask the owner before adding subnet role tags to that VPC | #133 |
| 2026-11-25 | The identity provider is a standalone Keycloak that S.R.C. does not manage, on Fargate behind the same ALB | #133 |
| 2026-11-25 | One pack for each environment for now. Replaced on 2026-12-02 | - |
| 2026-11-25 | The #148 design is approved. Coder runs its published image without a licence key; its chart is not vendored, and the release record names the remote chart, pinned, which the layer fetches at apply | #148 |
| 2026-11-25 | JupyterHub uses `SharedPasswordAuthenticator` with a generated password | #148 |
| 2026-11-25 | The Keycloak route includes `/admin` | #148 |
| 2026-11-25 | Load balancers are internal only | #148 |
| 2026-11-25 | The live run goes through the product: the wizard and `clanker install` / `clanker uninstall --cloud aws`. No hand scripts | #133 |
| 2026-11-27 | On AWS the core uses Amazon Bedrock in the account it runs in, through its instance role, with no API key | #133 |
| 2026-11-30 | Development environments use one T3 approver. Two-person approval stays a capability, not a requirement while developing | #201 |
| 2026-11-30 | The owner sets the deadlines and does the approvals | - |
| 2026-12-02 | An upgraded core brings the platform code of its release in a pull request of its forge, which goes through the pipeline | #258 |
| 2026-12-02 | The macOS app updates itself with Sparkle, as zag does. The wizard and the dashboard say when a newer release is out | #260 |
| 2026-12-02 | An environment runs several packs side by side (`docs/PACKS.md` part C) | #315 |
| 2026-12-02 | Posit Connect is a pack with Posit's published chart, chart repository and images, under their published names. A person gives its licence (a key or a file) at install; it is an encrypted secret of the environment, never in the repository, a plan, a log or an audit event, and the scrubber hides it | #316 |

### What the core sends outside the network of the customer

Besides the calls to the cloud and to the model provider, the core sends one HTTPS GET a day
to `https://api.github.com/repos/statik/site-reliability-clanker/releases/latest`, to know
whether a newer release is out (#260). The request has no token, no cookie and no query. It
carries nothing about the person or the installation except the User-Agent
`site-reliability-clanker/<version>`. A core whose network does not reach GitHub logs the
failure at the level info and shows no notice. A `dev` build sends nothing. The wizard sends
the same request once for each start.

The rehearsal of the permissions (#273) puts texts with ARNs into the request for approval:
the account ID, the region, the names of the roles and of the policies. They go to each
notification channel as facts `Warning` (chat, email, webhooks), and with the plans to the
model of the Explainer and of the Reviewer.

## Open issues worth knowing

| Issue | What |
|---|---|
| #133 | The AWS run: plan, steps and decisions in its comments |
| #162 | Retry the discovery document of the identity provider at start |
| #356 | Scope the managed policies of the roles of `20-cluster` by tags, after a live run records the calls of the VPC CNI and the service controller. Since #212 no pod reaches the node role (hop limit 1), and the role of the EFS CSI driver trusts only its controller in the cluster of the environment. Neither has run on AWS: after the apply of `20-cluster` that rolls the nodes, make a new claim with the EFS storage class and check that it binds |
| #206 | `TestTheNumberOfT3ApproversIsOneUnlessThePersonChoosesTwo` depends on map order (flaky in CI) |
| #179 | `TestTheNotifierGivesARequestForApprovalToTheApp` writes after the database closed (flaky in CI) |
| #148 | The pack design. Only Open OnDemand is left |
| #194 | The eval check `no_invented_pods` misses pods of a deployment named after the pack |
| #172 | The approval page looks for the action `delete`; the plan facts say `destroy` |
| #51 | Other findings of the Reviewer evals (items 2 to 4). Item 1 is done: each role scrubs each value before the JSON frame. `secret_leakage` of the Investigator and of the Reviewer needs a new live round |

The issues with the label `needs-owner-review` (#6 to #26, #40, #45, #49, #148) wait for the
owner. Several are settled by later decisions; the owner closes them.

## How to continue

1. Read this file, section 12 of `docs/PLAN.md`, #133 and #148 with their comments.
2. Fix #162 if time allows.
3. The owner runs the live AWS test. Help with the inputs, read the logs, and prove the
   removal. Do not create or change anything in an AWS account yourself.
4. The small fixes: #206, #179, #172, #194, #51.
5. Open OnDemand needs the runtime on hosts (`docs/PACKS.md` section B.14).
6. To run the demo again from nothing: `make destroy`, `make clean-data`, `make demo`.

## Rules that cost time when they are forgotten

- `CLAUDE.md` has the standing rule: merge a pull request when its checks pass **and the
  change was run**. A unit test is not a run for a change to the control plane; use
  `scripts/verify/`.
- Do not create or change anything in a cloud account before the owner approves the cost.
  The owner runs the AWS installation.
- This repository is public. Never write an account ID, a profile name, the IDs of a network,
  a subnet or a security group, a DNS zone or domain, or a tag key or value of the
  organization in a commit, an issue or a pull request. Describe them in general words.
- Push with `git push https://github.com/statik/site-reliability-clanker.git <branch>` as its
  own command. A push over SSH needs the owner at the keyboard. Do not add
  `-c credential.helper`.
- A hook refuses a command line that has the push command and the name of the default
  branch, also inside a branch name, quoted text or `origin/<default branch>`. Give a branch
  a name without that word, and put such text in a file (`gh pr create --body-file`).
- A force push and `git reset --hard` are refused. When a pull request conflicts after
  another merge, rebase, push under a new branch name, open a new pull request and close the
  old one.
- Fetch over HTTPS: `git fetch https://github.com/statik/site-reliability-clanker.git main`.
- Each agent works in its own worktree and its own scratch folder. `cd` in a worktree moves
  the session: use absolute paths or `git -C`.
- One agent edits `docs/HANDOFF.md` at a time. Two pull requests that both change it
  conflict.
- **The kind cluster is shared, and so is the demo on port 7070.** Agents take a lock before
  they use it: `mkdir` of a lock directory in the scratch folder of the session (it fails
  when another agent holds it; retry every 60 seconds), with the name of the agent in a file
  `owner` inside it. The user who is done destroys its environment, stops the `clanker up`
  that it started and removes its PostgreSQL container, then removes `owner` and the lock
  directory.
- **Run local checks with every AWS variable removed** (`AWS_PROFILE`, `AWS_ACCESS_KEY_ID`,
  `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_REGION`, `AWS_DEFAULT_REGION`). The
  shell inherits the owner's AWS session, and a check or a test could reach the real
  account. The AWS checks remove them themselves.
- Run one verify script at a time against the demo. `core-check.sh` and `nanos-check.sh`
  need a checkout with no change that is not committed.
- The schema has no migration. A change to a table needs `scripts/verify/fresh-run.sh`,
  which starts from an empty database.
- Do not script an approval through the dashboard. The checks approve through the API.
- A test that approves a change must end with `Orchestrator.WaitForApplies` (#75).
- CI runs the offline tests of `evals/` (#466), but not the tests of the site or of the iOS
  app. The live evals do not run in CI.
- When CI fails on #179 or #206 in a pull request that does not touch that code, run
  `gh run rerun --failed` and say so in the pull request.
- The disk is small. Docker stopped during the Coder run because the disk was full (#200).
  Prune Docker images and avoid large downloads.
- On a Mac whose Docker configuration names a credential helper, Helm hangs on an OCI chart.
  The runner avoids this since #197; `helm` by hand still hangs.
- The shell is bash 3.2. Put Python and long text in a file, not in a heredoc inside
  `$(...)`. A safety check refuses compound commands that remove things; run a removal as its
  own command, and use `trash`, not `rm -rf`.
- Measure complexity with `go run github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0 -over 8 <files>`.
- The site and the video: the video uses only the owner's ElevenLabs voice, never the macOS
  voice, and is not uploaded before the owner approves it by ear. The site and the video
  describe the product as designed and do not say "in progress"; reports, pull requests and
  this file say what ran. `site/README.md` has the build.
- The logs of the live eval rounds are in `evals/logs/` of the main checkout, which git does
  not track. Keep them: `report.py` needs them (`evals/README.md`).
- `docs/PLAN.md` sections 5 and 5.4 still describe the first design in places. Section 12
  is the record of the decisions.

## Nanos on a laptop

`ops/run-local.sh <binary> [port]` runs a static `linux/arm64` binary as a Nanos unikernel
under QEMU on an Apple Silicon Mac. Set `NANOS_CONFIG` to an `ops` configuration file to give
the program its environment. The script starts QEMU directly, because `ops run` fails on this
machine (QEMU 11.1.3):

| # | Defect | Workaround |
|---|---|---|
| 1 | `ops` passes `gic-version=2`. From QEMU 11.1, HVF on arm64 is GICv3 only: "HVF does not support GICv2 emulation" | `-accel hvf,kernel-irqchip=off` |
| 2 | `ops run --accel=false` passes `-cpu host`, which needs acceleration: "Invalid CPU model: host" | `-accel tcg -cpu max` |
| 3 | Nanos 0.1.56 for arm64 faults in early boot under HVF on an Apple CPU. The fix is only in the nightly kernel | The nightly kernel (the default of `NANOS_KERNEL`), or release 0.1.56 under TCG, or release 0.1.55 under HVF |

Limits: the nightly kernel changes each day; an image for EC2 uses a release. All local runs
boot with `-kernel`, not through UEFI. The result says nothing about x86 or EC2. With the user networking of QEMU, the host is `10.0.2.2` from inside the
unikernel.

## Approval in Slack

Issue #499 has the design. Its build order is built: the Slack app gets each click over
Socket Mode, the core has no endpoint for Slack, an admin sets up, changes and removes the
app while the core runs, through the API or in Settings, Slack of the dashboard, a person
approves with a dialog and rejects with a reason in a form, a person asks about the work
item of a request in its thread, and the incoming webhook of Slack is gone (see "The Slack
settings of the API", "The settings that the core writes", "The Slack page of the
dashboard", "Decisions in Slack" and "Ask in Slack"). Nothing has run against the real
Slack yet: the live test of #499 is next.

- The settings are `CLANKER_SLACK_BOT_TOKEN` (`xoxb-`), `CLANKER_SLACK_APP_TOKEN` (`xapp-`,
  scope `connections:write`) and `CLANKER_SLACK_CHANNEL`. The signing secret, the endpoint
  `/chat/slack/interactions` and its exemption in the gate are gone. So is
  `CLANKER_SLACK_WEBHOOK` with the webhook adapter of Slack in `internal/notify`: the app is
  the only way to Slack, and the local webhook sink takes only Teams and Discord. Every
  notification for Slack other than a request is `slackNotification` of
  `internal/chatops/slackmessage.go`, posted by the app, with its text escaped as a request
  is. `GET /notifications` shows Slack with `configured: false` while no app runs
  (`notify.Readier`).
- What ran on 2026-12-11 for the removal of the webhook: `go test ./...`, and the tests of
  `internal/chatops`, `internal/notify` and `cmd/clanker` with the race detector; 6
  mutations (the escape and the facts of a notification, the readiness of the control and
  of the list of channels, a send with no app, and no Slack adapter with the chat apps),
  each caught by a test; `ios/build.sh` on the simulator iPhone 18 Pro (124 tests); the
  lint, the types and the tests of the dashboard; `fresh-run.sh`, where the demo with no
  sign-in recorded its 16 Slack deliveries as skipped and showed Slack as not configured;
  `scripts/verify/chat_check.py` (62 s), `slack_admin_check.py` (32 s) and
  `aws-core-check.sh` (47 s), which now reads the link of the notification on the Discord
  webhook of the stand-in.
- The core calls `apps.connections.open` with the app-level token, dials the WebSocket and
  waits for `hello`. It sends the ack of each envelope before the work, and drops an
  `envelope_id` that it saw before (it remembers the last 1000). It pings every 30 s. On
  `disconnect` with `warning` or `refresh_requested` it opens the new connection while the
  old one still works, and reads the old one for one minute at most. After a lost
  connection it tries again with a random wait that doubles up to 60 s. It stops on
  `invalid_auth`, `not_authed`, `token_revoked`, `token_expired`, `account_inactive`,
  `not_allowed_token_type` and `link_disabled`, and logs the error. It stops also on the
  events `tokens_revoked` (with the bot token) and `app_uninstalled`, and when a call of
  the Web API gets one of these errors for the bot token.
- A call of the Web API that gets 429 waits as `Retry-After` asks (30 s at most), and is
  sent 3 times at most.
- The scrubber removes `xox[abpre]-` and `xapp-` tokens.
- What ran on 2026-12-09: the tests of `internal/chatops` against the fake Slack
  `internal/chatops/slacktest` (ack before the work, a copy dropped, refresh, warning, a
  drop, no pong, no hello, a refused token, `link_disabled`, 429), and
  `scripts/verify/chat_check.py` after `fresh-run.sh`, with `scripts/verify/fakeslack`.
- Not confirmed against the real Slack: that Slack answers a WebSocket ping, how long it
  waits for an ack, that it sends an envelope again with the same `envelope_id`, that it
  closes the old connection soon after `refresh_requested`, and that a manifest with Socket
  Mode needs no request URL for interactivity.

### The settings that the core writes

- `internal/ownsettings` has one interface, `Writer` (`Put`, `Clear`), with three
  implementations: `Parameters` (Parameter Store), `Secrets` (Secret Manager) and `File`
  (`secrets.env` of the data directory, mode 0600, a new file and a rename). Each refuses a
  name other than `CLANKER_SLACK_BOT_TOKEN`, `CLANKER_SLACK_APP_TOKEN` and
  `CLANKER_SLACK_CHANNEL`, an empty value, a value over 4096 bytes and a value with a
  character other than a letter, a digit, `.`, `_` and `-`, before any call. An error of a
  store has the value replaced. The Slack settings of the API call the writer of the
  target: `File` on the local target with `--data`, `Parameters` on AWS with
  `CLANKER_PARAMETER_PATH`, and `Secrets` on Google Cloud. On the local target there is no
  writer when the environment or `.env` of the checkout sets one of the three settings
  with a value that is not the one in `secrets.env`: that value wins at each start, so
  Disconnect would not hold. With no writer the status says `writable: false` and each
  change is refused with the names of the three settings.
- The home stack on AWS makes the three parameters with the placeholder
  `not set: the core writes this setting` and `ignore_changes = [value]`. The role of the
  core has `ssm:PutParameter` on the three ARNs (`WriteItsOwnSettings`) and `kms:Encrypt`
  and `kms:GenerateDataKey` on the key through Systems Manager with the encryption context
  of the three ARNs (`EncryptItsOwnSettings`), and the key policy has the same grant
  (`CoreWritesItsOwnSettings`). `Clear` writes the placeholder back and deletes nothing:
  the parameter stays as the stack made it, and the role has no `ssm:DeleteParameter`. The
  history of a parameter keeps the values before, so the tokens must be revoked in Slack
  when they are replaced or removed. Disconnect revokes the bot token. Replace tokens
  (Save with a new check) revokes the bot token before after the new app runs, unless the
  new app has the same bot token or one of the same bot user: a revocation deactivates the
  bot user and removes it from its channels (the page of `auth.revoke`). The outcome is
  `old_bot_token` of `chat.slack_configured`.
- The home stack on Google Cloud makes the three secrets with no version, the accessor
  binding of the core on each, and the custom role `clanker_<env>_core_settings`
  (`secretmanager.versions.add`, `.list`, `.destroy`) on each of the three secrets only.
  The role Secret Version Manager has these and also `versions.enable`, `.disable`,
  `.get`, `secrets.rotate` and two `resourcemanager.projects` permissions
  (docs.cloud.google.com, IAM roles of Secret Manager, read on 2026-12-09). `Clear`
  destroys every version. The proof of the removal names the new role.
- The core reads the three settings at start as before. A setting of these three that is
  empty or holds the placeholder is no setting on each target (`ownsettings.NotSet` in
  `loadParameters`, `applySettings` and `loadEnvFile`).
- What ran on 2026-12-09: the tests of `internal/ownsettings` against the stand-ins
  `internal/setup/awstest` and `internal/gcptest` and a temporary directory, with the
  refusals, failed writes whose answer repeats the value, and writes at the same time;
  the tests of `cmd/clanker` that the core reads what each writer wrote and starts without
  a placeholder or an empty value; `tofu test` of both home stacks with the new runs
  `the_core_writes_only_its_own_settings`; and the test of `internal/setup/stack` that the
  names and the placeholder of both stacks are those of the Go code.
- Not verified: no apply of either home stack and no write against AWS or Google Cloud.
  Not known yet: whether a standard SecureString write needs `kms:GenerateDataKey` besides
  `kms:Encrypt` (the grant follows that of the inputs of the host packs), and that the
  custom role on a secret lets the core list and destroy its versions.

### The Slack settings of the API

- `chatops.SlackControl` holds the Slack app of the core. It starts, replaces and stops
  the app with no restart, and it is the notify adapter `slack`: the app while it runs,
  else `notify.ErrNotConfigured`, which the notifier records as `notify.skipped` after one
  try. With the sign-in the control always exists, so an admin can set up Slack on a core
  that started with no Slack settings. A core with no sign-in has no adapter `slack`, and
  its Slack deliveries are skipped too.
- The routes are below `/api/v1/settings/slack` (`internal/api/slack.go`). `GET` (the
  status) is for any signed-in person. `check`, `channels`, `join`, `test`, `save`,
  `channel` and `disconnect` are `POST` routes for the role admin. `ops/chat/README.md`
  has the table. A route answers 404 on a core with no sign-in.
- Check keeps the two tokens for 15 minutes in memory under the ID of a draft, and writes
  nothing. It refuses swapped tokens, an install across an organization
  (`is_enterprise_install` of `auth.test`) and two tokens of two apps (`app_id` of
  `auth.test` and `connection_info.app_id` of the hello). The channel list reads 10 pages
  of 200 channels at most and then says `more`. A test runs the app of the draft in the
  channel until Save or the end of the draft, so that the click comes; Save keeps that
  connection. A failed write puts the settings before back.
- The status has the state (`not_configured`, `connecting`, `connected`, `disconnected`),
  the workspace, the app, the channel, the start of the connection, the reconnects in the
  last 24 hours, the last error, the newest test ("Click received from <account>") and a
  warning when `num_connections` of the hello is more than the connections of this core.
- The audit events: `chat.slack_configured`, `chat.slack_channel_changed`,
  `chat.slack_tested`, `chat.slack_revoked`, `chat.slack_disconnected` (by the admin, or by
  `chatops` with the reason when Slack ends the app) and `chat.slack_connection_failed`
  (once, after 5 minutes with no connection). Each has the actor, the workspace, the app
  and the channel, and no token. Issue #499 named them `chat.slack.<name>`; an event type
  of the core has the form `group.name` (`internal/audit/doc_test.go`), so the name is
  `chat.slack_<name>`.
- Disconnect stops the app, revokes the bot token with `auth.revoke` and clears the three
  settings. The page of `auth.revoke` (docs.slack.dev, read on 2026-12-09) names bot and
  user tokens and no app-level token, and the pages of the tokens and of
  `apps.connections.open` name no method that revokes one, so the answer tells the admin
  to delete the app-level token in Basic Information of the app.
- What ran on 2026-12-09: the tests of `internal/chatops` (`slackcontrol_test.go`), of
  `internal/api` (`slack_test.go`) and of `cmd/clanker` against the fake Slack, with
  `secrets.env` in a temporary directory; and `scripts/verify/slack_admin_check.py` after
  `fresh-run.sh`, with `scripts/verify/fakeslack`.
- Not confirmed against the real Slack: that the events `tokens_revoked` and
  `app_uninstalled` come over Socket Mode with the `bot_events` of the manifest, that
  `auth.test` answers `app_id` and `is_enterprise_install` (the field names come from the
  types of the Node SDK of Slack), and the fields of a Slack Connect channel. The writers of
  AWS and Google Cloud were not called by the API outside the unit tests. A
  replace with another bot token of the same bot user ran only in a unit test of `retire`:
  the fake Slack has one bot token for each app.

### The Slack page of the dashboard

- `GET /api/v1/settings/slack/manifest` (admin) answers the app manifest that
  `chatops.NewSlackManifest` makes for the environment of the core, and `create_url`,
  `https://api.slack.com/apps?new_app=1&manifest_json=<manifest>` with the JSON of the
  manifest URL-encoded (a space as `%20`). The manifest has a bot user, the bot scopes
  `chat:write`, `channels:read`, `groups:read`, `channels:join` and `app_mentions:read`, the
  bot events `app_mention`, `app_uninstalled` and `tokens_revoked`, interactivity and Socket
  Mode with no request URL, `org_deploy_enabled: false` and no token rotation. The app and
  its bot user are named `S.R.C. <env>`, cut to 35 characters (`display_information.name`).
  Sources, read on 2026-12-10: the app manifest reference
  (https://docs.slack.dev/reference/app-manifest) and "Configuring apps with app manifests"
  (https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests).
  `ops/chat/slack/manifest.yaml` is the manifest of the environment `local`, and
  `slackmanifest_test.go` fails when they differ. The status has `bot_name`, the handle of
  the bot user, for `/invite @<handle>`.
- `web/src/pages/slack/` has the page, in Settings. An admin sees four steps: Create (the
  manifest with copy and download, and the link), Install and paste (two password fields
  and Check, then the workspace, the app, the bot user, the warning and the time left of
  the 15-minute draft), Channel (the picker with the members; Join for a public channel,
  `/invite @<bot>` for a private one, Slack Connect refused) and Test and save (the test
  message, the wait for "Click received from <account>", then Save). After the setup the
  page shows the status, with Change channel (steps 3 and 4), Replace tokens (steps 2 to 4)
  and Disconnect (a dialog, then what became of the bot token and the advice for the
  app-level token). The page counts the draft down with the clock of the browser and goes
  back to the paste step at its end, or when the core answers 404 for the draft. When
  `writable` is false the buttons are off and the page says why. Other people see the
  status only.
- What ran on 2026-12-10: the tests of `web/src/pages/slack/` (each step, an expired draft,
  400, 403, 409), of `internal/chatops` (the manifest, the file, the name, the link) and of
  `internal/api` (the manifest route for each role); and the whole flow in a browser with
  `agent-browser`, against a local core with `scripts/verify/fakeidp` and
  `scripts/verify/fakeslack`: Create, a refused paste, Check, Join, Test with a click sent
  through the fake, Save, Change channel, Replace tokens with the same tokens (no
  revocation), the status of an approver, Disconnect (`auth.revoke`), and a core with the
  Slack settings in the environment (`writable: false`).
- Not verified: the link and the manifest in the real Slack; a draft that runs out in the
  browser (only the unit test with a fake clock); the connection warning on the page (it
  needs a second connection of the app, so only the unit tests show it); a private channel
  that the app is not in (Slack lists only the private channels of the app, so the picker
  never shows one).

### Decisions in Slack

- The request has the facts of the page of the work item (`internal/chatops/request.go`):
  Environment, Layer (of the current plans), Tier, Destroys or replaces (from the facts of
  the current plans, the lines of `orchestrator.DestructiveLines`, at most 10 names),
  Approvals (`ValidApprovers` of `ApproversNeeded`, such as "0 of 1"), and Proposed by and
  Branch (`orchestrator.Proposer`). The warnings of the notification stay. Each value is
  scrubbed. Below them a context block has the commit (10 characters), the binding (12)
  and the time. Teams gets the same facts.
- Approve has a confirmation dialog (`confirm` of the button) with what the plans destroy
  or replace, in 300 characters with the count of the names that do not fit. A request of
  tier T3 has only Ask and Open in S.R.C.
- Reject runs the checks of `Service.Ready` (the link, the role, the work item, the tier,
  the binding, and the outcome that the sweep reads) and opens a form with `views.open`
  and the trigger_id of the click. The form offers Reject or Request changes, Reject alone
  for a run of a runbook (`orchestrator.RunbookOf`), and a reason of 2000 characters at
  most. Its `private_metadata` is the work item and the binding. The ack of a
  `view_submission` with no reason, with no request or from another workspace carries
  `response_action: errors`, and the work stops there. Otherwise the submission goes
  through `Service.Decide`, with the reason as the comment.
- A click or a form from another workspace than the one of `auth.test` decides nothing and
  records `chat.refused` by `chatops` (the work after the ack of a form records it). The
  core keeps the workspace from `auth.test` at start, from the check of a draft, or from
  the first click.
- After a decision in Slack the app posts in the thread of the request (`thread_ts`):
  "Approved by <name>.", "Rejected by <name>: <reason>" or "Changes requested by <name>:
  <reason>", with the reason scrubbed. Then the sweep closes the request. The answer to a
  form is a `chat.postEphemeral` in the channel of the request.
- A decision on the dashboard, through MCP or in Teams goes into the thread of the newest
  request of the work item in Slack (`Service.decidedElsewhere`, from the event
  `approval.recorded` of the audit log): "Approved by <name> on the dashboard.", "Rejected
  by <name> through MCP with <client>: <reason>" or "... in Microsoft Teams". The platform of
  the `origin` of the event tells where; a decision in Slack has its reply from the click
  already. A decision of the API has no origin, so one from the phone app or with an API
  token also reads "on the dashboard". The reply comes from the subscription to the audit log, which drops events for a
  slow reader, so a reply can be missing; the request still closes with the sweep.
- A work item of a tier that chat decides (T0 to T2) waits for one approval at most
  (`policy.Approvals.Required` and `RunApprovers`), so a decision in chat always ends the
  request, and the Approvals of an open request do not change after a click.
- `chat.postMessage` waits for its turn in its channel, one post a second
  (`internal/chatops/slackpace.go`), and then the 429 handling as before.
- At start, a saved bot token that `auth.test` refuses with a stop code moves the saved app
  to Disconnected with `chat.slack_disconnected` by `chatops`, as a refusal at run time
  does (`SlackControl.describe` uses the app that runs).
- What ran on 2026-12-10: the tests of `internal/chatops` against the fake Slack (the facts
  and the limits of the blocks, the dialog, T3, the form with and without a reason,
  Request changes, a run with Reject alone, a request that is over, a form that Slack did
  not open, another workspace for a click and for a form, the thread, the pace of a
  channel, the bot token refused at start), with the race detector, and mutations of the
  workspace check, the form checks, the thread, the ephemeral answer, the pace, the
  checks before the form, the dialog and the limit of 10 names, each caught by a test; and
  `fresh-run.sh`, then `scripts/verify/chat_check.py` (45 s), `slack_admin_check.py` (30 s)
  and `chat_check.py` again, with `scripts/verify/fakeslack`.
- Not confirmed against the real Slack: the shape of the chosen radio button in
  `view.state.values` (from the types of the Node SDK of Slack), that an ack with
  `response_action: errors` over Socket Mode keeps the form open, how a confirmation
  dialog looks with a long text, and that `chat.postEphemeral` reaches a person in a
  private channel.

### Ask in Slack

- Each request has Ask (`clanker_ask`, the value is the work item), also a request that is
  over and a request of tier T3. A click runs the checks of a question
  (`Slack.questionChecks`): the workspace, the message of the click (its `container`) must
  be a request of the same work item, the link, the role (`GetUserByEmail`, any role), the
  work item, and the limit. Then `views.open` opens a form with one question of 2000
  characters at most; its `private_metadata` is the work item, the channel and the ts of
  the request. The ack of a submission with no question, a question that is too long, no
  request or another workspace carries `response_action: errors`; another workspace also
  records `chat.refused` after the ack.
- An event `app_mention` with `thread_ts` of the message of a request (`chat_messages`) is
  a question about its work item, with the mentions of the bot user (from `auth.test`)
  taken out. A mention elsewhere gets a `chat.postEphemeral` in its thread that says to ask
  in the thread of a request.
- The app posts "Working…" in the thread (for the form, below "*<name> asked:* <question>",
  scrubbed and cut at 500 characters), asks `agent.AskAbout`, and puts the answer in its
  place with `chat.update`. `AskAbout` is the Ask of the page of the work item with the
  intents that read other work items (waiting, patches, changes, restore, upcoming, access)
  turned off, so they fall back to the records of the work item; failure, approval and
  duration stay. The answer is scrubbed, and an answer over 4000 characters is cut with a
  link to the page of the work item. The question and the answer go into the conversation of
  the work item, as on the page. The daily limits of the agent apply
  (`agent.BudgetError`), and replay mode answers with the records.
- Only a linked account can ask (an account with no link gets the link prompt). A person
  can ask `chatops.AskLimit` (10) questions in an hour, counted in the memory of the core;
  a question over the limit gets the time to wait in an ephemeral answer and no audit
  event. `CLANKER_TEST_SLACK_ASKS_PER_HOUR` (1 to 10) lowers the limit for
  `chat_check.py`; the core takes it only with `CLANKER_SLACK_API_URL` on the loopback
  interface. Each question records `chat.asked` (`question_length`, `via`, `origin`), never
  the text. A question of a person with no role, or from another workspace, records
  `chat.refused` with `via`. `agent.AskAbout` records `agent.answered`, with the question in
  its data, as the Ask of the page does.
- What ran on 2026-12-11 (UTC): the tests of `internal/agent` (a question about one work item
  shows no other work, keeps its own intents, stops at the daily cap, and gives the records
  in replay mode) and of `internal/chatops` against the fake Slack (Ask through the form and
  through a mention, a mention outside a thread, an unlinked asker, a person with no role,
  another workspace, the limit with a fixed clock, a long answer, the daily cap, scrubbing, a
  decision on the dashboard, through MCP and in Teams in the thread), with the race
  detector, and 25 mutations, each caught by a test; and `fresh-run.sh`, then
  `scripts/verify/chat_check.py` (60 s) and `slack_admin_check.py` (32 s), with
  `scripts/verify/fakeslack` and the agent in replay mode.
- Not confirmed against the real Slack: that the event `app_mention` of a reply in a thread
  has `thread_ts` (its reference page shows no reply), and that `chat.update` of a reply in a
  thread keeps it in the thread. No live model answered a question in Slack.

## What is not built

- A pull request for a change to a runbook or to the policy: the `runbooks` repository
  cannot change after it is seeded (`docs/PLAN.md` section 5.6).
- A page to manage users.
- The end of the token of the phone app by the app itself. A person can end it before its
  twelve hours in the list of tokens in Settings (`DELETE /api/v1/tokens/{id}`, event
  `token.revoked`), but the app does not call the endpoint on sign out: the token that it
  gets has no number, and the app cannot tell which row of its list is its own.
- A "defer" decision, and a way to change the maintenance windows after the first start.
- Quiet hours, escalation and threading for notifications.
- A test of the approval in chat against the real Slack and the real Teams (issue #49; for
  Slack, the live test of #499).
- OAuth for MCP clients (the core as the OAuth server of `/mcp`), which Claude Desktop needs,
  and a token that only `/mcp` takes: a client that can read its token can also call the API
  (#427, `docs/MCP.md`).
- The broker paths for Google Cloud and Azure.
- Several packs in one environment.
