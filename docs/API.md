# Control-plane API and event schema

The dashboard uses only this API. All paths start with `/api/v1`. All bodies are JSON. An
error has the form `{"error": "message"}` with a 4xx or 5xx status.

The prototype has no authentication. The header `X-Clanker-User` names the user. The server
enforces the role of that user for decisions, runbooks and debug sessions.

Read endpoints that show state accept `as_of=<timestamp>`. They then answer from the audit
log and the snapshots as of that time.

## Endpoints

| Method and path | Purpose |
|---|---|
| `GET /me`, `POST /me/seen`, `GET /users` | Current user; mark the visit for the catch-up panel; demo users |
| `GET /tokens`, `POST /tokens`, `DELETE /tokens/{id}` | The tokens with which a program works as a person: git on the command line, a script, the phone app, an AI client. Each token has the role of its person at each request. A token is `id`, `name`, `kind` (`personal`: made here; `device`: made by `clanker login` or the phone app, for 12 hours), `scope`, `email`, `created_at` and `expires`; the database keeps only the SHA-256 of the secret. The `scope` says where the token works: `api`, the API and git, or `mcp`, only the MCP server at `/mcp`. A token of `clanker login` has the scope `api`, and so does each token from before the scope. No route changes the scope of a token: a person makes a new token. `GET` lists the tokens that did not end: those of the person, and of every person for an admin. `POST` body `{"name", "scope", "days"}` makes a personal access token of 1 to 90 days and answers `{"token", "secret"}`; nothing shows the secret again. Only a browser session makes a token (403 for a request with a token, so that a token cannot make its successor); a name that is empty, longer than 60 characters or that does not print, a scope that is not `api` or `mcp`, and a life outside 1 to 90 days answer 400. `DELETE` revokes a token of the person, or any token for an admin, and answers the token; the next request with it answers 401. Another number answers 404. The audit events are `token.made` and `token.revoked`, without the secret. A control plane with no sign-in answers 404 |
| `GET /overview` | Environments with health and versions, counts, waiting items, catch-up, chain status. Each environment has `packs`, its installed packs as `GET /environments/{env}/packs` gives them (now, also for an `as_of` in the past), and `versions` has the release of each installed pack by its name. `waiting` holds the work items that wait for a decision of a person: in `AwaitingApproval`, and incidents in `NeedsHuman`. The `waiting` count of the catch-up counts the same work items, so a `Superseded` work item is in neither. The `failed` count of the catch-up leaves out a failure of a work item that is now `Superseded` |
| `GET /work-items`, `GET /work-items/{id}` | List; detail with plans, approvals, jobs, grants, pull request, diff and events. The field `approvers_required` of the detail is the number of different approvers that the tier of the work item needs now: for tier T3 the number of `policy/approvals.json` in the `runbooks` repository, and at least 1 for a run of a runbook that waits for a decision. `valid_approvers` of a run of a runbook leaves out the person who asked for it, unless one person approves alone. The detail of a run of a runbook has `requester`: `name`, the person who asked for it, and `may_approve`, true only when one person approves alone. The detail of a change that a person proposed with a push (`docs/GIT.md`) has `author` in the same form: `name`, the person who pushed the branch, and `may_approve`, false only at tier T3 when one person does not approve alone; `valid_approvers` then leaves out the author. `valid_approvers` are the people whose approval covers the current commit and plans. `outcome` is the last change of state: `state`, `from`, `by` (for a failed work item, the one that failed it), `reason` and `at`. `links` has `retried_by`, the work item that runs this one again, `rolled_back_by`, and `superseded_by`, the later work item that superseded this one. `run_again` says whether the work item can run again now: `possible`, with a `reason` and a `blocker` when it cannot, and the `roles` that may run it again. The field `retry_of` of a work item names the work item that it runs again, or is `""`. The detail of an incident has `incident`: the fields of `run_again` (`possible` is true only in the state `NeedsHuman`), and `runbooks`, the definitions of the runbooks that can run for it now: tier T1 with a standing approval. The detail of another kind has no `incident`. The detail of a drift check has `drift`: `report` (`unexpected`, the differences of its plans, and `delegated`, what another tool owns; each line has `id`, `layer`, `address`, `kind`, `namespace`, `name`, `field` (`label`, `annotation`, `secret`, `attribute`, `object` or `output`), `key`, `environment` and `code` (the values; an annotation of an object that is not a namespace has none), `detail`, `changed_by` (the field managers of `managedFields`, without OpenTofu), `owner`, `reason` and `work_item` of a delegation, and `keepable`), `notes`), `approvers` (the approvers of each delegation by its work item) and `keepable` The `facts` of each plan come from the plan JSON: the counts `add`, `change`, `destroy` and `replace`, and `resources`, each with an `action`: `create`, `update`, `replace` (`["delete","create"]` or `["create","delete"]` of OpenTofu) or `destroy` (`["delete"]`). A read of a data source and a resource that does not change are not in it. A plan with another list of actions, such as `["forget"]`, fails. A plan of an environment on AWS that changes something has `rehearsal`: what the IAM simulator says about the calls of its apply for the applier role of its layer, from the permission table of the platform code at the commit of the plan. It has `role` (`applier-<layer>`), `calls` (the number of calls that the simulator got), `refusals` (each with `action`, `resource`, `by`, what refuses the call, and `text`, "This apply would be refused: …"; also a call on a resource that the simulator does not take, such as a path ARN of EKS, that a scope policy of the account denies there), `unchecked` (the AWS resource types of the plan that the table has no entry for), `guessed` (the actions whose ARN the table only guesses, so that a pass is not a proof) and `error` (why the rehearsal did not run or did not finish). A refusal never blocks an approval. A plan on the local target, and a plan from before the rehearsal, has no `rehearsal`. The detail also has `deferred_layers`, the layers that are planned at apply time, and `layer_previews`, one preview for each of them, with its `resources` and a price. On AWS a preview has `rehearsal` in the same form: the calls of the apply when each resource of the preview is created. The host steps of 50-app (`terraform_data.host_step` and `terraform_data.licence` of a pack) select the entries of `clanker host run` for their pack. A preview with an error or without resources has no `rehearsal` |
| `POST /work-items/{id}/run-again` | Run a work item that failed or has changes requested again, as a new work item with the same kind, environment, title and layers, and the same pull request when it has one, brought up to date with main. The new work item is planned in the background and needs a new approval. No body. The answer is the new work item. A work item that changes no layer, that did not stop, that already runs again, whose pull request is not open, or that failed during its verification answers 400 or 409 with the reason; so does one while an open work item of its environment changes one of its layers. A blank slate needs an admin, another kind an approver or an admin. A failed run of a runbook (kind `runbook:<pack>/<name>`) runs again as a new request of the same runbook, environment, parameters and title, as `POST /runbooks/{pack}/{name}` makes it: `Approved` and started at once under a standing approval, or in `AwaitingApproval` without one. A run with no record of its parameters, or whose request does not pass the checks now, answers 409 with the reason |
| `POST /work-items/{id}/decision` | Body `{"decision": "approve" \| "reject" \| "request_changes", "comment": "", "scheduled_for": ""}`. A work item in the state `Scheduled` accepts only `reject`, which cancels the apply. A work item in another state answers 409; for a `Superseded` work item the reason names the work item that superseded it, for example `WI-0013 does not wait for approval: WI-0014 superseded it`. A run of a runbook does not accept `request_changes` (400): it has no change to make. The person who asked for a run of a runbook cannot approve it (403), unless the approval settings let one person approve alone (`{"t3_approvers": 1}`); that person can reject it. The same holds for the author of a change of tier T3 that a push proposed. An approval of such a change while its branch has a newer commit than its plans answers 409: the work item plans the new commit, and the decision is on the new plans. The field `maintenance_window` of a work item is the start of the maintenance window that it waits for, or `""`. An approval through the MCP server also follows the two rules of `decide_work_item` (below) |
| `POST /work-items/{id}/resolve` | Resolve an incident in `NeedsHuman`. Body `{"note": ""}`; the note is required and says why, for example "transient during a deployment". The incident moves to `Done` with the note as the reason and records `incident.resolved` with `note`. The answer is the incident. An empty note answers 400. An approver or an admin |
| `POST /work-items/{id}/runbook` | Run a routine runbook of the pack of an incident in `NeedsHuman`, on the environment of the incident. Body `{"runbook": "", "params": {}}`; `runbook` is the name of a runbook of that pack (`packs` of the incident; an incident from before several packs is of the first pack). A request that does not fit the definition answers 400, and a runbook with no standing approval 409: an incident runs only routine runbooks. The runbook runs in the background as its own work item (kind `runbook:<pack>/<name>`), and the incident records `incident.runbook_started` with `pack`, `runbook`, `params` and `run`, the work item of the run. The answer is the incident at once; it stays in `NeedsHuman`. An approver or an admin |
| `POST /work-items/{id}/debug-session` | Open a read-only debug session for an incident in `NeedsHuman`, as `POST /debug-sessions` does, on the environment of the incident. No body. The incident records `incident.debug_session_opened` with `session`, and stays in `NeedsHuman`. The answer is the work item of the session at once. An approver or an admin |
| `POST /work-items/{id}/propose-change` | Ask the Author to propose a change for an incident in `NeedsHuman`. Body `{"note": ""}`; the note is optional and says what should change. The incident records `incident.change_requested` with `note`. The Author drafts a pull request in the background; the change is a new work item of kind `change` that is planned and needs approval like every change. The incident then records `incident.change_proposed` with `change` and `pr`, or `agent.failed` with the reason when the Author opened no pull request. The answer is the incident at once; it stays in `NeedsHuman`. An approver or an admin |
| `GET /work-items/{id}/plans/{layer}` | Plan JSON for one layer, without state values |
| `POST /work-items/{id}/verify-again` | Run the verification of a work item again, without a plan or an apply, after it failed in its verification: it failed while it was in `Verifying`, or the verifier failed it. No body. The answer is the work item in `Verifying`; the verification runs in the background. When it passes, the work item moves to `Done`. When it fails, the work item is `Failed` again with the new reason. It never starts a rollback. A work item in another state, or one that failed before its verification, answers 409 with the reason; so does one after a later work item applied one of its layers, and one while an open work item of its environment changes one of its layers. An approver or an admin. The detail of a work item has `verify_again` with the fields of `run_again`. Run again refuses a work item that failed during its verification |
| `GET /jobs/{id}/log` | Log of a plan, apply, runbook or debug job |
| `GET /events` | Audit events. Filters: `from`, `to`, `env`, `work_item`, `types`, `type_prefix`, `q`, `after`, `limit`, `order` |
| `GET /events/stream` | Server-sent events, event name `audit` |
| `GET /audit/verify`, `GET /audit/evidence` | Chain verification; evidence pack for a period |
| `GET /timeline` | Markers, future items and health buckets for `from` to `to` |
| `GET /topology?env=` | Nodes and edges of one environment. With an observation that is not stale and no `as_of`, the node of a component has the `status` `ok`, `degraded`, `down` or `unknown` and the `detail` "1 of 1 ready" |
| `GET /posture` | Version posture matrix: `components` (Kubernetes, the node image, Postgres, then each installed pack by its name, in the order of installation), `labels` (the title of each pack by its name) and a row for each environment |
| `GET /health?env=` | Health samples of the first pack of the environment. Each sample has `app`, the name of its pack |
| `GET /observation?env=` | The newest observation of the first pack of one environment (`docs/PACKS.md` section B.6) with two more fields: `age_seconds`, the seconds since the data arrived, and `stale`, true after 60 seconds. A stale record has each state `unknown`. With no data yet, each component is `unknown`, `stale` is true and `age_seconds` is -1 |
| `GET /access` | Identities, active grants, grant history |
| `GET /findings` | Detector findings. A finding of the detector `permission-trail` (detail `kind` `permission-table-gap`) is an action that the apply of a layer on AWS called and that the permission table does not list: `layer`, `action`, `work_item`, `job`, `grant` and `commit` of the apply, `calls` (how many calls of the action) and `event`, the first call (`action`, `event_source`, `event_name`, `event_id`, `time`, `region`, `invoked_by`, the service that made a call with the rights of the applier, and `error_code`). Its `work_item` is empty: the change that adds the action to the table handles it. A finding of the detector `licence` (detail `kind` `pack-licence`, `pack`, `status`, `action` `Give a licence`) is a host pack that runs without a licence and to which nobody gave one: a finding for a person, one for each addition of the pack, linked to the work item of "Give a licence", which closes it |
| `GET /notifications`, `POST /notifications/digest` | Channels, routing rules, delivery history; send pending digests |
| `GET /forge/repos`, `/forge/repos/{repo}/tree`, `/blob`, `/log` | Code browsing. `ref` and `path` are query parameters |
| `GET /forge/pulls`, `GET /forge/pulls/{id}`, `POST /forge/pulls` | Pull requests. `POST` body `{"branch", "title", "body", "env"}` opens one for a branch and starts the pipeline. Only a control plane with no sign-in takes `POST`; with a sign-in it answers 403, because the push of a branch `propose/<name>` opens the pull request (`docs/GIT.md`) |
| `GET /chat`, `POST /chat` | Ask. Body `{"work_item": "", "question": ""}` |
| `GET /agent/calls` | Model calls with model, mode (`openrouter`, `local`, `bedrock`, `vertex` or `replay`), tokens, cost and transcript |
| `GET /runbooks` | The runbooks of the `runbooks` repository, in the order of their packs and names: `pack` (each pack has its runbooks in `jobs/<pack>/`, so two packs can each have a runbook of one name), `name`, description, tier, inputs, outputs, who signed the standing approval (`standing_approver`, empty when nobody did) and when (`standing_signed_at`, empty for a signature from before this field) |
| `POST /runbooks/{pack}/{name}` | Start a run of a runbook of a pack on an environment, in the namespaces of that pack there. Body `{"env", "params"}`. The parameters must be exactly the inputs of the definition; a request that does not fit, or an environment that is not configured, answers 400 with the reason, and an environment whose targets are not known (before the first apply of the layer `40-platform`) 409. Nothing exists before these checks pass. The answer is the work item of the run (kind `runbook:<pack>/<name>`, `packs` the pack), which records `runbook.requested` with `pack`, `runbook`, `params`, `commit` and `standing_approver`. Under a standing approval, which covers only tier T1, the work item is `Approved` and the run starts at once in the background. Without one, it waits in `AwaitingApproval` for a decision, like a change: it needs the approvers of its tier and at least one, not counting the person who asked for it unless one person approves alone, and an approval starts the run with the script of the requested commit and the requested parameters. The grant of the run names the standing approval (`standing:<signer>`) or the approvers and the person who asked; the broker refuses a grant with a standing approval and other approvers, or with too few approvers besides the person who asked. Approver or admin |
| `POST /runbooks/{pack}/{name}/standing-approval` | Sign the standing approval of a runbook of a pack as the person behind the request. It covers every later run until somebody revokes it, and a new signature replaces the one before. No body. The answer is `{"pack", "runbook", "signer", "signed_at"}`. A runbook with no definition, or whose tier is not T1, answers 400 with the reason. Approver or admin; another role gets 403 |
| `DELETE /runbooks/{pack}/{name}/standing-approval` | Revoke the standing approval of a runbook of a pack, also one that another person signed. A run that started goes on. The answer is the approval with an empty `signer` and `signed_at`. A runbook with no standing approval answers 409. Approver or admin |
| `POST /debug-sessions` | Open a recorded, read-only debug session. Body `{"env", "reason"}`. The session runs in the background, and the answer is its work item (kind `debug-session`) at once. The work item ends `Done` or `Failed`; the transcript is the log of its job of kind `debug` (`GET /jobs/{id}/log`), and a failure is the reason of the change to `Failed`. Approver or admin |
| `POST /environments/{env}/blank-slate` | Open the blank-slate work item. While an open work item of the environment changes one of its layers, it answers 409 with the reason. Admin |
| `GET /packs?env=` | The catalog of application packs for one environment (default: the first), as `{"env", "packs"}`. Each pack has `name`, `title`, `description`, `version` (of the pack), `first_release`, `origin`, `needs` (what the platform makes for it and the values that a person gives, such as a licence, each a sentence), `installed`, `blocked`: why it cannot be added now, empty when it can (`docs/PACKS.md` part C), and `licence_inputs`: the `key`, `title` and `kind` of each input of the licence of a host pack, which a person can give with the addition or later (`docs/PACKS.md` E.12), empty for another pack |
| `GET /environments/{env}/packs` | The installed packs of an environment, in the order of their installation: `name`, `position`, `version` and `sha256` of the pack, `origin`, `hostname` (the core gave it a host name), `work_item` and `added_at` of its addition, `title`, `url` (its address, empty before the layer applied it), `release` (the version that the layer declares), `health` (its newest sample, or null), `routes_by_host`, `credentials` (the `key` and `title` of each generated input, without a value), `description` (of the pack, which can name where a person gets its licence) and `licence`: null, or for a host pack whose inputs are a licence (`docs/PACKS.md` E.12) `needed` (no licence that a person gave is on the host: none was given, or the step `licence` has not brought it), `given`, `given_at` and `given_by` (the keys of the inputs that a person gave, never a value), `status` (the lines of the status of the licence manager that the newest step on the host printed, with key lines hidden), `status_at`, `status_work_item`, and `inputs` (the `key`, `title` and `kind` of each input of the licence) |
| `POST /environments/{env}/packs` | Add a pack of the catalog. Body `{"name", "inputs"}`; `inputs` is optional and only for a host pack, as for `POST .../inputs`: the core writes them into the parameters of the host before it opens the work item, so that its apply runs the step `licence` after the install. The answer is the work item (kind `pack-add`) with its pull request, which plans in the background and waits for the approvals of tier T3. A pack that is installed, that shares a name with an installed pack, that needs a host name on a target with no domain, or whose inputs are in no setting answers 400 with the reason. While an open work item of the environment changes `40-platform` or `50-app`, the answer is 409 with that work item. Approver or admin |
| `DELETE /environments/{env}/packs/{name}` | Remove a pack and its database. The answer is the work item (kind `pack-remove`), which applies `50-app` before `40-platform`. The last pack of an environment answers 400, and an open work item of the environment that changes `40-platform` or `50-app` answers 409. Approver or admin |
| `POST /environments/{env}/packs/{name}/inputs` | Give inputs to an installed host pack after its install, such as a licence of Posit Connect ("Give a licence", `docs/PACKS.md` E.12). Body `{"values": {"<key>": "<value>"}}`: each key an input of the pack that a person gives, a file in base64 (at most 4096 bytes after decoding), a key on one line. The core writes each value and each generated input into the SecureString parameters `/clanker-host/<env>/<name>/inputs/<key>`, removes the parameter of each other input of the same group (a key after a file removes the file), keeps the revision and the keys in its database, and opens the work item `pack-inputs`, which plans only the step `licence` of the pack in `50-app`. The answer is `pack`, `given` (the keys), `work_item` (or null) and `note`; while another work item changes `50-app` the note names it, and the core opens the work item when that one ends (a work item of new inputs only when it applied `50-app`). The Overview offers it also for a pack whose licence is on the host, as "Give a new licence", for the licence that a person buys after a trial. No answer, log or event holds a value. A pack on Kubernetes, a core on the local target, an unknown or generated key and a value that is not valid answer 400. Approver or admin |
| `POST /environments/{env}/packs/{name}/credentials` | The generated inputs of an installed pack with their values, such as the password of the first administrator of Posit Connect or the shared password of JupyterHub (`shared-password`, the one password of every user): `credentials`, a list of `key`, `title` and `value`. The core makes each value again from the signing key of its broker. The audit event `pack.credentials_read` names the reader and the inputs, without a value. A pack that is not installed answers 404. Admin |
| `POST /environments/{env}/drift-check` | Run a drift check of the environment now (`docs/PLAN.md` section 5.8). No body. The answer is `{"work_item"}` at once; the check (kind `drift`) plans the applied layers `30-data`, `40-platform` and `50-app` in the background. It ends `Done` (tier T0) when the plans change nothing, and waits for approval otherwise: the approval reconciles. Each check stores its drift report and records `drift.checked` with the counts `unexpected` and `delegated`, the `owners` and the `notes`. An environment with no applied layer answers 400. Approver or admin |
| `GET /environments/{env}/drift` | The rules of drift of the environment on `main` (`platform/drift/<env>.json`): `file`, and `rules`, each with `kind` (`keep` or `delegate`), `entry` (the entry of the file) and `approvers`, the people who approved the work item that added it |
| `POST /environments/{env}/drift/keep` | Keep this change. Body `{"work_item", "differences", "reason"}`: a drift check that waits for approval, the IDs of lines of its report (`u1`, …) that are `keepable`, and why. The core rejects the drift check with a comment that names the new work item, and opens a work item of kind `drift-keep` with a pull request that adds the labels and annotations to `keep`. It is tier T2 at least and needs approval also when its plans change nothing. A line that cannot be kept, an empty reason or rules that are not valid answer 400; a check that does not wait, or an open work item on `30-data` or `40-platform`, 409. Approver or admin |
| `POST /environments/{env}/drift/delegations` | Delegate keys or Secrets to another tool. Body `{"owner", "reason", "labels", "annotations", "secrets", "drift"}`: the tool, such as `kyverno`; label and annotation keys or prefixes such as `policy.example.com/*`; Secrets `<pack>/<pack>-inputs` (not of a host pack); and optionally a drift check that waits for approval, which the core rejects as for Keep. The answer is `{"work_item", "pr"}` of a work item of kind `drift-delegate`, tier T3 at least. A pattern of the platform (a key that starts with `clanker`), a kept key, a key that another delegation names or another Secret answers 400. Approver or admin |
| `DELETE /environments/{env}/drift/delegations/{work_item}` | Remove the delegation that the work item added. Body `{"reason"}`. The answer is a work item of kind `drift-delegate` with a pull request, tier T3 at least; its plan shows what the platform changes back. Approver or admin |
| `GET /sim`, `POST /sim/advance`, `POST /sim/scenes/{name}` | Simulator: virtual clock and scenes of the scripted month |
| `GET /settings/model` | The language model of the control plane, for every role of a user. `mode` is `openrouter`, `local`, `bedrock`, `vertex` or `replay`. In the mode `vertex`, `provider` is "Gemini on Vertex AI", each model is a Gemini model ID without the prefix `google/`, `region` is the location of Vertex AI and `project` is the Google Cloud project; there is no token in the answer. `provider` is the name for a person. `models` is the model of each role (empty in the mode `replay`); in the mode `bedrock` each model is the ID of an inference profile. `base_url` is the endpoint of the mode `local`, without a user, a password or a query. `region` is the AWS region of the mode `bedrock`, or the location of the mode `vertex`. `key_set` says whether a key is set; the answer never holds a key or a part of one. `local` is the local inference: `available` (with a `reason` when false), `url`, `running`, `version`, `model`, `model_present`, `model_loaded` and `started_by_src` |
| `GET /settings/approvals` | The approval settings that the control plane reads now from `policy/approvals.json` of the `runbooks` repository: `repository`, `file`, `t3_approvers` (1 or 2), `one_person_alone` (true with 1) and `mcp_approve_tiers`, the tiers that a person may approve through the MCP server, from the lowest (`[]` for none; a file without the key gives `["T1", "T2", "T3"]`). Any role. A settings file that is not valid answers 500 with the reason |
| `POST /settings/model/local/start` | Start the local inference: start the Ollama server when it does not answer, then load the model into memory. No body. The answer is the settings with `done`, a sentence that says what was done. Admin; another role gets 403. A control plane that cannot control a model server (`available` is false), and a server that does not hold the model, answer 409 with the reason |
| `POST /settings/model/local/stop` | Stop the local inference: unload the model, and stop the Ollama server only when this control plane started it. `done` says which of the two was done. No body. Admin; the same refusals as the start |
| `GET /version` | The version of the control plane for every role: `version`, such as `v0.4.0` or `dev`. For an admin, `newer_release` is there when a release of S.R.C. newer than `version` is out: `latest` (its tag), `running` and `url` (its page on GitHub, with the release notes and the downloads). The core asks GitHub once a day and this endpoint reads the last answer; a failed check gives no `newer_release` and no error. A `version` that is not a release or a build after one, such as `dev`, never asks |

With a sign-in, the server checks the scope of the token of each request before its route,
on every path: the API, the stream of events, git, the pages and the paths that need no
signed-in user. A token of scope `mcp` passes only on `/mcp`. Each other path answers 403
with the name and the scope of the token and the route, such as `the token "claude-code" has
the scope mcp: it works only on the MCP server at /mcp, not on GET /api/v1/me`, and records
`token.refused`. A token of scope `api` passes on every path. A browser session has no scope.

Git over HTTP is at `/git/<repository>.git`. With a sign-in, git gives a token of scope `api` as the password of basic authentication (`GET /tokens`), and only an approver or an admin pushes. A push answers with report-status, so git shows a refusal as `! [remote rejected] <branch> (<reason>)`, and with messages that git shows as `remote: …`. The rules of a push with a sign-in (`docs/GIT.md`):

- Only the repository `platform-live` and only one branch `propose/<name>` for each push. Every other reference, such as `main`, `upstream`, `platform-update/*`, the branches of the core and tags, is refused with how to propose instead.
- The first push of a branch makes the person its owner. Only the owner pushes to it again, force-pushes or removes it.
- A branch moves only from the commit that git read; otherwise the push is refused, and the person fetches first.
- The first push opens a pull request against `main`, with the subject of the newest commit as its title and the person as its author, and a work item of kind `change` in the environment of the core. A new push plans the same work item again while it waits (`Detected` to `AwaitingApproval`, or `ChangesRequested`), opens a new work item on the same pull request after the work item ended (with `retry_of` after a failure), and is refused while the work item is `Approved`, `Scheduled`, `Applying` or `Verifying`. A push that removes the branch closes the pull request and ends a waiting work item `Rejected` ("withdrawn"). Before each plan the core merges `main` into the branch; a conflict moves the work item to `ChangesRequested` with how to rebase.

A control plane with no sign-in refuses a push to `main`, `upstream` or a branch of a release, and stores any other branch; `POST /forge/pulls` opens its pull request.

A collector sends its metrics to `POST /otlp/v1/metrics`. This path is not below `/api/v1`
and needs no signed-in user. The body is an OTLP request for metrics in JSON, at most
2 MiB, with no compression. The header `Authorization: Bearer <token>` carries the
collector token of one environment, and the core keeps the observation of that
environment. The answer is `{}` with the status 200. The errors: 401 with no valid token,
413 for a body over the limit, 400 for a body that is not such a request, and 503 while
the targets of the environment are not known, which is before the first apply of the layer
`40-platform`.

The MCP server of the control plane is at `/mcp` (`docs/MCP.md`). This path is not below
`/api/v1`. It speaks the Model Context Protocol over streamable HTTP: a request of the
revision 2026-07-28 or later stands alone, and a client of the revisions 2024-11-05 to
2025-11-25 has a session, which ends after 30 minutes without a request and at a restart.
With a sign-in, each request needs `Authorization: Bearer <token>` with a token of
`GET /tokens`, of either scope; the session cookie and basic authentication do not count. A request with no
bearer token, a token that ended or was revoked, or a token of an email with no user answers
401 with `WWW-Authenticate: Bearer`. A browser request from another site answers 403, and so
does a request of another person in the session of a client. In the demo, the header
`X-Clanker-User` names the user. Each tool calls the handler of one route with the
credentials of the request, so it answers what the route answers:

| Tool | Route |
|---|---|
| `get_overview`, `list_work_items`, `get_work_item`, `get_plan`, `get_job_log`, `list_events` | `GET /overview`, `GET /work-items` (filtered by `state`, `env` and `kind`, newest first, `limit` 1 to 200, default 20), `GET /work-items/{id}`, `GET /work-items/{id}/plans/{layer}`, `GET /jobs/{id}/log` (the last `lines`, 1 to 5000, default 400), `GET /events` (`limit` 1 to 500, default 50) |
| `verify_audit_chain`, `list_findings`, `list_runbooks`, `list_packs`, `list_installed_packs` | `GET /audit/verify`, `GET /findings`, `GET /runbooks`, `GET /packs`, `GET /environments/{env}/packs` |
| `run_runbook`, `add_pack`, `remove_pack`, `give_pack_inputs`, `propose_change`, `ask` | `POST /runbooks/{pack}/{name}`, `POST /environments/{env}/packs` (no inputs), `DELETE /environments/{env}/packs/{name}`, `POST /environments/{env}/packs/{name}/inputs`, `POST /work-items/{id}/propose-change`, `POST /chat` |
| `decide_work_item` | `POST /work-items/{id}/decision` with `approve`, `reject` or `request_changes` |

Before the route, `decide_work_item` checks `approve`, in any spelling, against two rules.
The tier of the work item must be in `mcp_approve_tiers` of the approval settings
(`GET /settings/approvals`; by default T1, T2 and T3). And the person must not have asked
for the work item through MCP: its event `workitem.created` has `requested_via` with
`platform` `mcp` and the same `person`, whatever the client. Each refusal answers 403 with
the reason, the tier, the approvals that the work item has and needs, and the address of its
page, and the work item records `approval.refused`. An approval that passes goes to the
route as the person of the token, which applies the rules of the dashboard; the
orchestrator checks the two rules again under the lock of the decisions. A settings file
that is not valid answers 500 with the reason. The resources
`clanker://work-items/{id}`, `clanker://work-items/{id}/plans/{layer}` and
`clanker://runbooks/{pack}/{name}` read the same routes. Each result is the JSON of the
answer, with each secret value replaced, inside `<untrusted-data>` tags after one line that
says that it is data; it has no `structuredContent`. An answer of more than 1 MiB of JSON is
refused with 413. A refusal reads `Refused (<status> <text>): <reason>`, and a failure
`Failed (<status> <text>): <reason>`. Each call records `mcp.tool_called` or
`mcp.resource_read`.

`GET /healthz` says whether the core is ready, for people, the dashboard, the wizard and the
last step of the installer. This path is not below `/api/v1` and needs no signed-in user.
The answer is `ok` with the status 200. The header
`X-Clanker-Version` names the release of the program of the core, such as `v0.5.0`. A core
whose program has no version sends no header, and so does a core of a release before this
header. After a run, the installer on AWS checks that the core that answers names the
release of the run.

`GET /livez` is the liveness of the core, which the load balancer of the core on AWS checks.
It needs no signed-in user and names the release like `/healthz`. It answers `ok` with the
status 200 while the core makes progress, also while it is not ready, and 503 with `the core
made no progress for <time>` when the core made no progress for 2 minutes: then the group
replaces it.

While the core is not ready, each request, `/healthz` and every other path but `/livez`,
gets the status 503 and a line of text that says why:

| Answer | When |
|---|---|
| `the control plane starts` | From the start of the program until the control plane is ready, also after it took the writer lock again |
| `waiting for the writer lock; held by a session since <start>, last active <time>` | Another core holds the writer lock of the database |
| `the database connection was lost; reconnecting` | The session that holds the writer lock ended, such as at a restart or a failover of the database, and the core cannot take the lock again yet |
| `waiting for the identity provider <issuer>; try <n> failed` | The sign-in is on, and the identity provider did not answer its discovery document. The core tries again after 2 s, then after a pause that doubles up to 30 s, for up to 10 minutes; each try has a limit of 20 s. Then the start fails with the error of the last try |

The core runs every statement on the session that holds its writer lock, so it neither
writes nor reads while it does not hold the lock: reads also get 503. When that session
ends, the program keeps running and stops the work of the control plane: the loops of the
scheduler, the monitor, the detector, the notifier and the chat apps end, an open event
stream ends, and the work in progress can write nothing more. The core then takes the lock
again as at its start, ends the work that the loss interrupted as at a restart (a running
job is lost, an apply or a verification in progress fails, a plan in progress is planned
again), records `core.database_reconnected` and starts its work again. A request that the
core took in the 2 seconds before it found the loss fails: with the error of the connection
and the status 500, with 503 and the error `the session that held the writer lock of the
database ended; …`, or with a connection that closes without an answer.

## Work item states

`Detected`, `Drafting`, `Planned`, `AwaitingApproval`, `ChangesRequested`, `Approved`,
`Scheduled`, `Applying`, `Verifying`, `Done`, `Failed`, `RolledBack`, `Rejected`,
`NeedsHuman`, `Superseded`.

A work item leaves `Failed` with Verify again, which moves it to `Verifying`, or when later
work supersedes it, which moves it to `Superseded` (by `orchestrator`). A later work item
supersedes a failed one of the same environment when it ends `Done` after it applied layers
and passed its verification, the failure came before that end, it applied at least one layer
of the failed work item, and it changed every layer that the failed work item did not apply
(a layer without an apply that succeeded; none, when the failed work item failed in its
verification). The verification checks the whole environment through the application, so
its pass also verifies the layers that the failed work item applied. A work item without
layers is never superseded. The failed work item records `workitem.superseded` with
`superseded_by` and `layers`, and the reason of the change is "WI-… ended Done: its
verification checked the whole environment after it applied <layers>". At start, the core
marks the failures that earlier runs superseded in the same way.

A drift check (kind `drift`) becomes `Superseded` when the pull request of a change of the
rules of drift of its environment merges before the check started its apply: its plan
was made with the old rules (`docs/PLAN.md` section 5.8). The event `workitem.superseded`
has `superseded_by`, the work item of that pull request, and `state`.

An update of the platform code (kind `platform-update`) also becomes `Superseded` when the
update of a newer release of its environment waits for approval, or ends `Done` because its
plans change nothing. It must not have started its apply: it is in `Detected`, `Drafting`,
`Planned`, `AwaitingApproval`, `ChangesRequested`, `Approved` or `Scheduled`. An update in
`Applying` or `Verifying` is left alone, and so is the update of another environment and an
update that runs again as another work item: the state of that work item decides. The
pull request of the newer release merges that release with `main`, and `main` does not have
the older release, so the newer update has the changes of the older one. The pull requests
give the order of the releases: an update with a lower pull request number is older. The
orchestrator closes the pull request of the older update, marks its plans superseded, records
`workitem.superseded` and moves it to `Superseded`, by `orchestrator`, with the reason
"WI-… updates the platform code to a newer release, which has the changes of this one. Pull
request #… is closed". The older update is not planned again, and its request in chat
changes to "Superseded by WI-…".

An incident that the Investigator cannot end moves from `Drafting` to `NeedsHuman` and
records `incident.escalated`: when no routine runbook mitigates it, and when a step fails or
does not help, such as the debug session, the diagnosis, or a mitigation runbook that fails
or after which the error rate does not return to zero. In the second case the event has
`tried`, what the Investigator tried, and `reason`, why it did not help, and the reason of
the change of state says both. An incident that a stop of the core interrupted moves to
`NeedsHuman` too (by `orchestrator`). An incident never ends `Failed`. It waits in
`NeedsHuman` until a person resolves it, which moves it to `Done`. Running a runbook, opening
a debug session or proposing a change for it leaves it in `NeedsHuman`. At start, the core
moves each incident that is `Failed`, from before this rule, to `NeedsHuman` (by
`orchestrator`); the reason keeps the reason of the failure.

## Audit event

```json
{
  "seq": 82, "ts": "2026-11-18T05:42:14.781Z", "wall_ts": "2026-11-17T03:42:20.101Z",
  "type": "apply.succeeded", "actor": "runner", "env": "local", "layer": "50-app",
  "work_item": "WI-0002", "summary": "Applied 50-app",
  "data": {"job": 9, "grant": "G-e66ca7056c8f", "plan_sha256": "…", "commit": "…"},
  "prev_hash": "…", "hash": "…"
}
```

`ts` is virtual time. `wall_ts` is real time. `hash` covers every field and `prev_hash`.

## Event types

| Group | Types |
|---|---|
| Work items | `workitem.created` (with `retry_of` for a run again; with `requested_via` when a person asked for the work item through the MCP server: `platform` `mcp`, `client` and `person`), `workitem.state_changed`, `workitem.run_again` (on the old work item, with `run_again_as`), `workitem.superseded` (on the superseded work item, with `superseded_by` and `layers`, the layers of the later work item; for an update of the platform code also `pr`, its closed pull request, and `state`, its state before), `workitem.resumed` (the control plane stopped while the work item was planned; it is planned again, with `state`) |
| Pull requests | `pr.opened`, `pr.updated` (also when a push to a branch `propose/<name>` brings a commit to plan: `pr`, `branch`, `commit`, `paths` and `author`), `pr.merged` (with `planned: false` for the pull request of a release that merged without a plan), `pr.closed` (the author removed the branch of a proposal: `pr`, `branch`) |
| Git | `git.pushed` (a person pushed a branch: `repo`, `branch`, `old`, `new`, `action`, one of `create`, `update`, `force` and `delete`, and `pr`), `git.push_refused` (a push was refused: `repo`, `refs` and `reason`). Both name the person as the actor |
| Platform code | `platform.update_proposed` (the pull request of a release: `release`, `pr`, `branch`, `paths`, `layers`, `unplanned_layers`, `bootstrap`, `new_inputs` (the names of the installed packs whose inputs changed since the last apply of `40-platform` when the pull request changes `50-app`; the work item plans `40-platform` before `50-app` for them), `conflicts`), `platform.update_conflicts` (the files that main and the release both changed; the pull request keeps the version of main), `platform.update_failed` (the start could not bring the platform code of its release; also a finding of the detector `platform-update`) |
| Plans and policy | `plan.created`, `plan.failed`, `plan.refused`, `plan.within_envelope`, `plan.rehearsed` (on AWS: `role`, `calls`, `refusals`, the texts of the calls that the IAM simulator refuses, `unchecked`, `guessed`, `error` and `preview`, true for the rehearsal of the preview of a layer that is planned at apply time), `policy.evaluated`, `review.completed` (the adversarial review of the plans: `policy_tier`, `proposed_tier`, `tier`, the higher of the two, and `concerns`), `preview.failed` (no preview of a layer that is planned at apply time; the plan goes on) |
| Approvals | `approval.requested` (with `destroys` when the plans destroy or replace a resource: one line for each, such as `destroy aws_db_instance.main in 30-data`; with `permission_warnings` when the rehearsal of a plan refuses a call or did not run in full; each is a fact `Warning` of the notification; with `author`, `branch` and `pr` for a change that a person proposed with a push, the facts `Proposed by` and `Branch`), `approval.recorded`, `approval.refused` (the core refused a decision: `decision` and `reason`; both have `origin` for a decision from a chat app or from the MCP server, which then has `platform` `mcp`, `client`, `client_version`, `credential` and `credential_name`; a decision through the MCP server also has `via` `mcp` and `client`, and the summary of `approval.recorded` ends with "through MCP with <client>"), `standing_approval.signed`, `standing_approval.revoked` |
| Access | `grant.issued`, `grant.debug_issued`, `grant.revoked`, `grant.expired`, `grant.revoke_failed`, `credential.issued` (on AWS, the STS session of a grant: `grant`, `role_arn`, `session_name`, `expires`, and `cluster` with a kubeconfig), `credential.left_to_expire` (on AWS, the grant ended; STS cannot revoke its session, which works until it expires) |
| Applies | `apply.waits_for_window` (a change waits for its maintenance window: `window_start`, `apply_at` and `tier`), `apply.started`, `apply.succeeded`, `apply.failed`, `apply.refused`, `apply.error` |
| Verification | `verify.requested` (Verify again, by the person who asked), `verify.passed`, `verify.failed`, `verify.error` (Verify again could not record its end), `rollback.authorized`, `rollback.failed`, `rollback.refused` |
| Runbooks | `runbook.requested` (on the work item of the run, with `pack`, `runbook`, `params`, `commit` and `standing_approver`, empty without a standing approval), `runbook.succeeded`, `runbook.failed`, `runbooks.added` (the merge of an addition committed the runbooks of the pack to `jobs/<pack>/`: `pack`, `files`), `runbooks.removed` (the merge of a removal took them away: `pack`, `files`, `standing_approvals_revoked`), `runbooks.moved` (the first start of this core moved the runbooks of the first pack from `jobs/` to `jobs/<pack>/`: `pack`, `runbooks`, `commit`) |
| Detectors | `finding.opened`, `detector.failed`, `trail.checked` (the calls of an apply on AWS read from CloudTrail: `job`, `grant`, `calls`, `unlisted`, the actions that the permission table does not list), `trail.check_failed` (the calls of an apply could not be read: `error`) |
| Drift | `drift.checked` (on the work item of a drift check: `unexpected` and `delegated`, the counts of the lines of its report, `owners`, the tools that own a delegated line, and `notes`, what the check could not read), `drift.rules_changed` (the pull request of a change of the rules of drift merged: `keep` and `delegate`, whether each list changed, `added`, the records of the added entries, `approvers` and `file`) |
| Packs | `pack.loaded` (at start, the application pack that the core loaded, once for each change: `name`, `version`, `source`, `tag`, `commit` and `sha256`), `packs.changed` (the pull request that adds or removes a pack merged: `kind` and `pack`), `pack.credentials_read` (an admin read the generated inputs of a pack, such as the password of the first administrator of Posit Connect: `pack` and `inputs`, the keys, never a value), `pack.inputs_given` (a person gave inputs to a host pack, such as a licence: `pack` and `inputs`, the keys, never a value), `pack.inputs_left` (the parameters of the inputs of a removed host pack could not all be removed: `pack`), `licence.status_failed` (the core could not keep the status of the licences from the log of an apply of `50-app`), `inputs.compare_failed` (after a work item ended, the core could not compare the inputs of the packs with the last apply), `inputs.restart_failed` (on a work item of new inputs, the incident runbook that restarts a pack could not run or did not end `Done`: `pack` and `runbook`) |
| Incidents | `incident.opened`, `incident.diagnosed`, `incident.escalated` (the incident moves to `NeedsHuman`; with `tried` and `reason` when a step failed or did not help), `incident.resolved` (by the Investigator after a mitigation, or by a person with `note`), `incident.runbook_started` (a run of a runbook for the incident, also the mitigation of the Investigator and each run again of such a run, with `retry_of`), `incident.debug_session_opened`, `incident.change_requested`, `incident.change_proposed` |
| Agent | `agent.drafted`, `agent.explained`, `agent.answered`, `agent.failed`, `agent.budget_reached` |
| Notifications | `notify.sent`, `notify.failed`, `notify.skipped` |
| Chat | `chat.linked` and `chat.unlinked` (a person linked or unlinked a chat account: `email` and `origin`), `chat.refused` (a decision in chat was refused before it reached the core: `decision`, `reason` and `origin`) |
| Tokens | `token.made` and `token.revoked` (a person made or revoked a token: `token`, the ID of the list, `name`, `kind` and `email`, the person of the token; `token.made` also has `scope` and `expires`; never the secret), `token.refused` (the server refused a request with a token whose scope does not cover the path: `token`, `name`, `kind`, `scope`, `email` and `route`, the method and the path, without the query; its actor is the person of the token) |
| MCP | `mcp.tool_called` (a client of the MCP server called a tool: `tool`, `client` and `client_version`, as the client names itself, `credential` and `credential_name`, the number and the name of the token of the person (`GET /tokens`), `arguments` (the inputs of a host pack by their keys, never a value), `outcome` (`ok`, `refused` or `failed`), `status`, the HTTP status that the API gives the same request, and `reason`), `mcp.resource_read` (a client read a resource: the same fields, with `uri` in place of `tool` and `arguments`) |
| Settings | `model.local_started`, `model.local_stopped` |
| Core | `core.database_reconnected` (the core holds the writer lock again after the session of the lock ended: `lost_at`, the time of the loss in UTC, and `outage_seconds`, the time until the core held the lock again), `runner.refused` (the dispatcher refused a request with the token of a running job: `request`, `kind`, `checkout`, `remote` and `reason`), `task.failed` (a task that a request started in the background failed, such as the plan of a pull request that a person opened) |
| Simulator | `sim.scene_started`, `sim.clock_advanced`, `sim.release_published`, `sim.advisory_published`, `sim.manual_change`, `sim.fault_injected`, `sim.images_published`, `sim.volume_samples` |
