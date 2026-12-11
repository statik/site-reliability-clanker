# Checks against the running local demo

These scripts drive a real control plane on `http://127.0.0.1:7070`. They are how a change
to the control plane is verified before it merges. They need Docker, the tools of the local
target and Python 3.

`aws-core-check.sh`, `aws-emulator-check.sh` and `keycloak-signin-check.sh` choose free ports with `free_ports.py` each time they start, so that two of them can run at the same time. `fresh-run.sh` stops only the control plane that runs in its own checkout.

| Script | What it does | Time |
|---|---|---|
| `fresh-run.sh` | Destroys the local environment, empties the data directory, starts the control plane and runs `month.py` with all ten scenes | About 10 minutes |
| `month.py <scene>...` | Waits for the first deployment, then runs each scene. It approves what waits through the API: as `alice` (or the person from the wizard), and as `bob` too when the work item needs two approvers (`approvers_required`). It fails when a work item does not wait until its last approval or still waits after it. At the end it verifies the audit chain | Depends on the scenes |
| `month.py storage-growth` | Runs the scene that is not part of the scripted month: eight days of samples of the database volume, the forecast, the finding and the typed change that grows `postgres_storage_gb`. The scene writes the samples; nothing measures the volume of the local target. `month.py` approves the work item, and the apply can replace the StatefulSet of the database. To stop at the approval page, send `POST /api/v1/sim/scenes/storage-growth` with `curl` and reject the work item | A few minutes |
| `sweep.py` | Calls every read route of the API, the event filters and one Ask question. It lists each answer that is not 2xx. `GET /topology` without `env` answers 400; that is correct | Under a minute |
| `stale_plan.py <new directory>` | Pushes two branches that change different lines of one file with the git client, opens two pull requests, and approves them one after the other. The second plan is stale: the forge must merge, the plan must run again and the approval must be asked again | About 3 minutes |
| `pack_check.py <pack> [--upgrade-to V] [--bad V --expect Failed\|RolledBack]` | Checks an application pack on a control plane that runs it, with no model key. It waits for the blank-slate work item, approves it as `month.py` does and checks that the verification reports the first release of the pack. It runs `restart-component` for each component that the definition of the runbook permits. `--upgrade-to` pushes a branch that sets the version line of the local application layer with the git client, opens the pull request through the API, approves it and checks the running version. `--bad` does the same with a version whose verification fails and checks the end state; after `RolledBack` the rollback must end `Done` with the version from before. For a pack with release records the branch of `--bad` also adds the record of the bad version, a copy of the record of the version before it: the old artifacts run, so the verification fails, and its `schema_change` decides between `Failed` and `RolledBack`. At the end it verifies the audit chain. Start the control plane for it on a new environment: `clanker destroy --env local`, then `CLANKER_AGENT_MODE=replay clanker up --pack <pack> --data <new directory>`. The tests of its parts: `python3 -m unittest discover -s scripts/verify -p 'test_*.py'` | About 3 minutes on a new environment when Docker has the images |
| `drift_check.py [--secret-pack NAME]` | Checks the drift report and its three actions (`docs/PLAN.md` section 5.8) on a control plane of the local target, with real OpenTofu plans on kind. `kubectl` stands in for the tools of a security team: it writes a label or a Secret with the field manager of the tool (`policy-engine`, `kyverno`, `external-secrets`); no policy engine and no operator is installed. A label on the namespace of Paperboat is a difference that names its field manager, and the approval of the drift check removes it. The same label again is kept with Keep this change (a pull request of tier T2), and the next check finds no difference. Another label on two namespaces is delegated to `kyverno` (a pull request of tier T3); the next check ends `Done` with no reconciliation and the report says "owned by kyverno". With `--secret-pack`, the Secret `<name>-inputs` of an installed pack with an input is delegated to `external-secrets`: its plan destroys the Secret that the platform made, `kubectl` writes the Secret of the tool, and two checks find no drift. At the end it lists the rules with their approvers and verifies the audit chain. `CLANKER_URL` and `CLANKER_ENV` name the control plane and its environment; the cluster is `clanker-<env>`. Start it on a new environment | About 15 minutes |
| `chat_check.py <new directory>` | Restarts the control plane with the sign-in (the fake identity provider) and the Slack app. The stand-in for Slack is `fakeslack` (package `internal/chatops/slacktest`): the Web API, the response_url and the Socket Mode WebSocket. Checks that the app opens the WebSocket with the app-level token and that the old interactivity endpoint is closed. Pushes a tier T2 change to a branch `propose/...`, which opens the work item, reads the request for approval that the app posts (the facts of the page of the work item, the commit, the binding and the dialog of Approve), and sends clicks as envelopes on the WebSocket: with no linked account, with another binding, from another workspace (refused, with `chat.refused`), after the link through the link page, and a copy of a click, which gets its ack and no answer. The approval goes into the thread of the request. A second T2 change is rejected through the form of Reject: `views.open` with the trigger_id of the click, a form with no reason that stays open with an error and decides nothing, then a reason that becomes the comment of the decision and goes into the thread, and an ephemeral answer. Then alice asks about the rejected change: through the form of Ask (the question and "Working…" in the thread, then the answer in their place with `chat.update`), through a mention of the app in the thread, and through a mention outside a thread, which gets a hint. bob, with no link, gets the link for a mention and for Ask. The core runs with `CLANKER_TEST_SLACK_ASKS_PER_HOUR=3`, so the fourth question of alice gets the time to wait and no reply. The check reads three `chat.asked` events with no question text, and the questions in the Ask of the page of the work item. A change of `policy/approvals.json` in `runbooks` (tier T3) gets a request with only Ask and Open in S.R.C. carol rejects it on the dashboard, in a browser session, and the decision goes into the thread of the request. At the end alice removes the link on the link page, so that the next check starts with no link, and the control plane restarts as the demo. It stops only the control plane of this checkout. No request goes to the real Slack | About 1 minute |
| `slack_admin_check.py <new directory>` | Restarts the control plane with the sign-in and with no Slack settings, then sets up Slack through the API as the admin carol: the status, a refusal for an approver, swapped tokens, the check, the channel picker, a refused Slack Connect channel, Join, a test message and its Confirm, and Save. Checks that Save turns Slack on with no restart of the process and writes the three settings into `secrets.env`. Then it runs the approval steps of `chat_check.py` in that channel and removes the link, sends the event `tokens_revoked` (Disconnected), disconnects Slack (the bot token revoked, the settings cleared) and reads the audit events of Slack. At the end it restarts the control plane as the demo. No request goes to the real Slack | About 3 minutes |
| `push_check.sh <core> <identity provider> <mailpit API> [cloud]` | Proposes changes with plain git on a core of the local target that has the sign-in on (the fake identity provider) and a first deployment that is `Done` (`docs/GIT.md`). Carol makes a token through the API of the dashboard and clones the platform repository with it. A clone with no token and a push to `main` are refused. A push of a branch `propose/...` that changes `api_replicas` opens a work item of tier T2 that waits with its diff and names carol; the email asks for the approval with "Proposed by: Carol Reyes"; alice approves; it applies, verifies and merges into `main`. Carol's approval of her own change of `10-network` (tier T3) is refused, and she rejects it. A fetch with the revoked token is refused. Run it on its own environment: a copy of the platform code whose `terraform.tfvars` of the local stacks name another `env_name`, network, registry port and public port, and `clanker up --source <copy> --data <new directory> --env <that name>` on other ports, with `CLANKER_OIDC_ISSUER` and the other settings of the sign-in | About 10 minutes on a deployed environment |
| `mcp_check.py <core> <identity provider>` | Checks the MCP server (`docs/MCP.md`) of a core of the local target that has the sign-in on (the fake identity provider), as a client of the revision 2026-07-28 with the tokens of scope `mcp` of carol and dave. A request with no token is refused; the API and git refuse the token of dave with its scope, and the audit log records `token.refused`; the client lists the tools and what waits. With no work item of tier T3 that waits, carol adds the pack nginx through MCP. The client reads the plan of the T3 work item. When carol asked for it through MCP, her approval through MCP is refused with the page of the dashboard and recorded on it (#432); else her approval through MCP counts and names the client. The first deployment then gets the approvals that it still needs in the dashboard, and carol rejects another work item through MCP. A run of `restart-component` under a standing approval ends `Done`; dave cannot start it; his revoked token is refused; the audit log names the client and the chain verifies. Run it on its own environment, as `push_check.sh` | About 3 minutes with the first deployment when Docker has the images, 1 after |
| `standing_approval_check.py <new directory>` | Restarts the control plane with `--demo=false` and the sign-in (the fake identity provider). The approver `alice` revokes the standing approval of `db-backup` through the API, and a run of it waits for a decision (`AwaitingApproval`), which she rejects; the viewer `dave` cannot sign. Then `alice` signs the standing approval, and `db-backup` must run to `Done` with a grant that names her standing approval (`standing:alice`). It checks the list of runbooks, the audit events, the chain and the error lines of the log. It stops only the program that listens on port 7070, and at the end it restarts the control plane as the demo | About 1 minute |
| `core-check.sh` | Builds a binary that carries its source files and starts it as the core on a cloud (`clanker up --cloud aws --demo=false`), outside a checkout, with its own PostgreSQL container. It checks the refusals at start, that nobody gets in without a sign-in, the sign-in of the first admin through the fake identity provider, the device flow with `clanker login` and the git credential helper, the dashboard, the seeded repositories and that the core left no file. It does not touch the local demo. The checkout must have no change that is not committed | About 2 minutes |
| `keycloak-signin-check.sh` | Starts Keycloak 26.8.2 in production mode with plain HTTP and the realm of `internal/setup/stack/keycloak-realm.json`, and the core as on a cloud with its own PostgreSQL container. Both listen on the private address of this machine, not on loopback. It checks from which source addresses Keycloak asks for HTTPS (with a second Keycloak that trusts `X-Forwarded-For`), that the core reads the discovery document and the keys, the sign-in of the admin in a real browser, the session cookie, `clanker login` approved in that browser, the second approver that the core makes from `CLANKER_APPROVER_EMAILS`, the refusal of a person who is not in the users table, the refusal after Keycloak marks the email address as not confirmed, and the refusal to start when `CLANKER_APPROVER_EMAILS` names the admin. It needs macOS. It does not touch the local demo | About 30 seconds |
| `nanos-check.sh` | Builds the same binary for `linux/arm64` and boots it as a Nanos unikernel under QEMU (`ops/run-local.sh`), with its own PostgreSQL container. It signs the first admin in through the fake identity provider, checks the dashboard and the seeded forge, pushes a branch with the git client, boots a second unikernel on the same database and looks for the branch. It needs `ops` and QEMU on an Apple Silicon Mac. It does not touch the local demo | About 1 minute |
| `restart_check.py <new directory>` | Starts a second control plane on the database of the demo, which must wait. Then it opens a pull request and kills the control plane in the middle of the plan: after the start the plan must run again and end in a request for approval. It approves, kills the control plane in the middle of the apply and starts it again. The work item must be `Failed`, its job `lost` and no grant open. It leaves a failed work item and possibly a partly applied change: run `fresh-run.sh` afterward | About 4 minutes |
| `runner-image-check.sh` | Builds the runner image for `linux/arm64` with `make runner-image` and checks its user, entrypoint, OpenTofu version (the CI pin), that it has no AWS CLI and that `clanker eks token` in it prints a token, and that `tofu init` of each AWS stack needs no network. Then `runnerharness` (a Go program) serves the runner routes of the dispatcher and starts each job in a new container: a plan, an apply with a changed plan file (refused) and the apply of the plan. The state is in an S3 bucket in a MinIO container. The check compares the plan hash, the tool digest and the outputs that the apply job reports, and reads the state and the absence of a lock from the bucket with the AWS CLI of this machine. It needs Docker Desktop and the AWS CLI v2. It does not touch the local demo | About 2 minutes after the first build |
| `aws-bootstrap-destroy-check.sh` | Runs `clanker bootstrap --cloud aws` and `clanker destroy --cloud aws` with the fixture stacks in `awsfixture` (only `terraform_data`, an `s3` backend) against a MinIO container with a KMS key. A stand-in on this machine answers the STS and SSM calls of the AWS SDK (`GetCallerIdentity`, `PutParameter`) and records the parameter and the key that signed each call; the AWS variables of the shell are removed and every endpoint is MinIO or the stand-in, so nothing reaches AWS. It checks the local apply, the move of the state into the bucket, the encrypted state object, the setting `CLANKER_AWS_BOOTSTRAP` (printed and written, without the sensitive output), a second bootstrap with the state in the bucket, a destroy that fails and destroys nothing when a state cannot be read, a destroy that stops at a missing input, and the destroy that skips the empty layers, moves `00-bootstrap` out of the bucket and destroys it. Then two local bootstraps with two data directories from this checkout (#140) and a local destroy of `00-bootstrap`. It needs Docker, Go, OpenTofu, the AWS CLI v2 and `jq`. It does not touch the local demo | About 1 minute |
| `aws-core-check.sh` | Starts the core in AWS mode (`clanker up --cloud aws --demo=false --fake-aws`) against stand-ins on this machine: `fakeaws` for Parameter Store, STS and ECS, MinIO for the state bucket, the fake identity provider, and the stand-in stacks of `fakeaws/fixture` as layers 10 to 50. The environment of the core holds only the parameter path, the region and `CLANKER_TEST_AWS_ENDPOINT`; every other setting comes from the stand-in for Parameter Store. Without `CLANKER_AWS_RUNNER` the core must stand by and name the setting. With every setting it must plan `10-network` (outputs only) in a runner task with an STS session and wait for approval. The settings have `CLANKER_T3_APPROVERS=1` and no `CLANKER_APPROVER_EMAILS`: the first deployment must need one approver, the approval of the admin through the API must approve it, and each layer must be planned and applied in runner tasks. The check reads the calls to the stand-in, the state and its encryption in the bucket, the outputs in the database, the link of the Discord message and the log of the core. Then it opens a debug session through the API, which answers with the work item at once, waits for the work item to end `Done` and reads the transcript from the log of its debug job. Each request of kubectl must reach the stand-in cluster with a token of `clanker eks token`, signed with the session of the debugger role. Last it starts a core with its own database and a `10-network` whose plan fails with an access denial of AWS: the work item must end `Failed`, and the `plan.failed` event and the end of the job log must hold the reason that the core read from the stand-in for the IAM toolbox with the keys of `--fake-aws`. No call goes to AWS. It needs Docker Desktop and the AWS CLI v2, which reads the bucket. It builds the runner image unless `RUNNER_IMAGE` names one. It does not touch the local demo or kind | About 5 minutes after the first image build |
| `aws-emulator-check.sh` | Runs the AWS path of the product against [AWS Emulator](#aws-emulator): the home stack in two phases, `clanker bootstrap --cloud aws`, the scope of the agent roles with `aws-emulator-scope.sh`, the core as a process on this machine with the session of the role of the core, the blank-slate work item with the real stacks of `platform/stacks/aws`, a removal that the guard of the plan must refuse, because a security group of the home stack lost the tag of the environment, and two runs of `clanker uninstall --cloud aws` that each end with the proof that nothing is left. Then it lists what the emulator still holds. No call goes to AWS. It needs Docker Desktop. It builds the runner image unless `RUNNER_IMAGE` names one, and the image of the emulator unless `EMULATOR_IMAGE` names one. It does not touch the local demo or kind | About 30 minutes |
| `aws-emulator-scope.sh` | Makes an instance, a security group, a bucket with an object, an RDS instance, a role, a role below the path of another environment, a secret, a log group and a parameter without the tag of the environment, and checks that the appliers, the runbook role and the planner cannot change, delete or read them. Each refusal says whether an explicit deny refused it or no policy allows it; where the policy of the role allows the call, only an explicit deny passes. It also checks that the calls of the environment itself work: a role below `/clanker-workload/<env>/`, the backup bucket, the database `clanker-<env>` and its admin secret, which the planner reads, and the state. `aws-emulator-check.sh` runs it after the bootstrap; it runs alone against an emulator that holds `00-bootstrap` | About 2 minutes |
| `aws-permissions-check.sh` | Renders the policies of the agent roles from `00-bootstrap` with the real AWS provider and fake keys (`tests/permissions.tftest.hcl`), and checks with `permaudit check` that they allow each call of `platform/stacks/aws/permissions.yaml`, or that a known gap stays refused, and that no `Deny` refuses a call of `platform/stacks/aws/workload-permissions.yaml`. No call goes to AWS. CI runs it. It needs OpenTofu and Go. See docs/HANDOFF.md, "The AWS permission audit" | Under a minute |
| `aws-pack-plan-check.sh` | Applies `platform/stacks/aws/40-platform` once with mock providers and two packs, then plans the layer with a pack added and with a pack removed (`aws-pack-plan/pack_plan.tftest.hcl`). Each plan must read the Envoy Service at plan time, so the address of the load balancer, the record of the packs and `public_address` keep their values (#360). The apply runs the wait script of `platform/modules/aws/service-address`, so the check puts the kubectl stand-in of `aws-pack-plan/stand-in` on PATH; that is why the test is not in `tests/` of the layer. No call goes to AWS or a cluster. CI runs it. It needs OpenTofu | Under a minute |
| `host-app-check.sh` | Runs the steps `install` and `licence` of a host pack (`platform/modules/aws/host-app/deploy.sh`) in an Ubuntu 24.04 container with systemd, as Run Command runs them: the commands come from a plan of the module by OpenTofu with fake keys. Stand-ins in the container serve the instance metadata, Systems Manager over HTTPS and a package server, and a loop device with the name of an EBS volume is the data volume. The stub application answers 402 without a valid licence, and its licence manager prints the key that it activates. It checks the install variable (no trial at the install), the status of the licence in the output, the licence file (root, mode 0600), a licence key, the first administrator of the hook of `connect-vm` with the generated password, a refused key and a refused file, and that no output and no log holds the key, a line of the file or a password. No call goes to AWS. It needs Docker, OpenTofu, Python 3 and `tofu init` of `platform/stacks/aws/50-app`. It removes its container and its image; after a failure it keeps the outputs of the steps | About a minute |
| `host-app-steps-check.sh` | Applies `platform/modules/aws/host-app` with mock providers in the order that a live installation of a host pack meets it: the first install, the update of the platform code (a new document), a licence given later, the same licence again and a new licence (`host-app-steps/steps.tftest.hcl`). The provisioners run the stand-in of `clanker host run` in `host-app-steps/stand-in`, which logs each step; the steps must be `install install licence licence`. No call goes to AWS. CI runs it. It needs OpenTofu | Under a minute |
| `gcp-core-boot-check.sh --project ID --zone ZONE --bucket NAME --yes-create` | The live check of the core on Google Cloud (#388, slice 1a). It builds the disk image of the core for Google Cloud from this checkout (`scripts/release/coreimage -cloud gcp`), or takes one with `--asset` and `--info`. It imports the image with `clanker gcp import-image` and creates one instance with gcloud: `c4a-standard-1`, or `t2a-standard-1` where the zone has no C4A (or with `--arch amd64`, an x86-64 fallback on `e2-small` with virtio-net, `pd-balanced` and no UEFI, for a Nanos whose gVNIC driver fails on Arm; `--nic` picks the driver), no external address, no service account, the label `clanker_env`, and vTPM and integrity monitoring without Secure Boot. It reads the serial console until the core stands by. At the end, also after a failure, it deletes the instance, the image and the uploaded object (looked up and deleted with the Storage API, not `gcloud storage`), and names each one that stays. It refuses to run without `--yes-create`. It calls Google Cloud with the sign-in of gcloud, so CI never runs it. It needs gcloud and Go, and without `--asset` also ops and pnpm | About 10 minutes |
| `permaudit` | The Go program of `aws-permissions-check.sh` (`check`) and of `gcp-permissions-check.sh` (`gcp-check`), a read-only audit of a live environment (`simulate`): `iam:SimulatePrincipalPolicy` for the planner and each applier with each entry of the table, and a read-only collection of the calls of the roles of `20-cluster` from CloudTrail (`workload-calls`, for `platform/stacks/aws/workload-permissions.yaml`). `simulate` and `workload-calls` call AWS with the credentials of the shell and write outside any git checkout. CI never runs them | About a minute |
| `gcp-permissions-check.sh` | Plans the bindings of the Google Cloud agent identities with a mock google provider (`00-bootstrap/tests/permissions.tftest.hcl`), and checks with `permaudit gcp-check` that they grant each entry of `platform/stacks/gcp/permissions.yaml` (or keep a known gap refused) and that each sensitive over-grant is listed. No call goes to Google. CI runs it. With `--render FILE --project ID --env NAME` it writes the planned bindings for `clanker gcp audit setup`. See docs/HANDOFF.md, "The Google Cloud permission audit" | Under a minute |
| `fakeidp` | A fake identity provider (a Go program) for the checks above and for `web/scripts/signin-check.mjs`. It signs in whoever a check names, with no password. Never use it for a real control plane | - |
| `fakeslack` | A fake Slack (a Go program around `internal/chatops/slacktest`) for `chat_check.py` and `slack_admin_check.py`: the Web API, the response_url, the Socket Mode WebSocket and a control API below `/control/`, where the check reads the calls and the acks (with the payload of an ack) and sends envelopes and events (also `app_mention` in a thread, which answers the ts of the mention). `chat.update` changes only a message that the fake posted, in its channel. `views.open` takes only the trigger_id of an envelope that the fake sent, once, for 3 seconds. Never use it for a real control plane | - |
| `fakeaws` | The stand-in for AWS of `aws-core-check.sh` (a Go program): SSM `GetParametersByPath` from a file, STS `AssumeRole` passed on to MinIO, ECS `RunTask`, `DescribeTasks` and `StopTask`, where a task is a container of the runner image and its private address is 127.0.0.1, the address from which a container of Docker Desktop reaches this machine, Bedrock `Converse` with fixed answers, `GetRequestAuthorizationDetails` of the IAM toolbox with the details of the one denial of the check, and S3 Control with `MethodNotAllowed`. In `aws-emulator-check.sh` it serves only ECS, Bedrock and S3 Control. The core calls it only with `--fake-aws` and the settings `CLANKER_TEST_AWS_*` on the loopback interface, and Parameter Store cannot give them. Never use it for a real control plane | - |

## What a good run looks like

- `restart_check.py`: the last line is
  `RESULT: both stops were reconciled and the second control plane waited`.
- `gcp-core-boot-check.sh`: the last line is
  `RESULT: the core booted on <machine type>, the metadata server and DNS answered, and it stands by`.
  Before it, the check prints the lines of the core from the serial console: the start with
  `cloud=gcp`, the project, zone and machine type from the metadata server, the addresses of
  `metadata.google.internal` and `www.googleapis.com`, and the standby with its reason.
- `nanos-check.sh`: the last line is
  `RESULT: the core ran as a unikernel, signed the admin in, took a push and kept it across a restart`.
- `core-check.sh`: the last line is
  `RESULT: the core signed in a person and a program, seeded the forge from memory and left no file`.
- `keycloak-signin-check.sh`: the last line is
  `RESULT: the core signed in a person and a program through Keycloak over plain HTTP on a private address`.
- `runner-image-check.sh`: the last line is
  `RESULT: the runner image planned and applied in separate containers with S3 state, refused a changed plan and left no lock`.
  Before it, the harness prints that the apply job reports the outputs `message` and
  `state_location` (the bucket of the backend), which the runner reads with
  `tofu output -json` from the state in the bucket.
- `aws-bootstrap-destroy-check.sh`: the last line starts with
  `RESULT: bootstrap moved 00-bootstrap into the bucket and wrote the setting`.
- `aws-core-check.sh`: the last line is
  `RESULT: the core on AWS read its settings from Parameter Store, explained and reviewed the first deployment with Bedrock, planned 10-network in a runner task with an STS session and S3 state, applied layers 10 to 50 after the one approval that CLANKER_T3_APPROVERS=1 asks for, ...`.
  Before it, the check prints 10 STS sessions, 10 runner tasks and 10 `credential.issued`
  events: a plan and an apply for each layer.
- `aws-emulator-check.sh`: the last line starts with
  `RESULT: against AWS Emulator 1.0.918, the home stack applied in two phases`.
  Before it, the check prints the size of the three policies of `00-bootstrap` (each at most
  6144), the number of refused calls and the line
  `SCOPE: the agent roles of emu changed, deleted and read nothing of another team or environment`,
  three lines that start with `WORKAROUND for the emulator`, the jobs of the blank-slate work
  item (10-network and 20-cluster applied, the apply of 30-data failed), a fourth
  `WORKAROUND` line for the refusal of `rds:CreateDBSubnetGroup` to 30-data (no other call of a
  job refused by IAM), the refusal of the removal that names the group without the tag, and
  `nothing is left`.
- `fresh-run.sh`: thirteen work items. Twelve end in `Done`. `WI-0005` (the faulty release)
  ends in `RolledBack`. `month.py` prints `chain: {'ok': True, ...}` and then
  `RESULT: 13 work items reached an end state and the chain verifies`. The error count
  after it is 0. A run that fails ends with `RESULT: the run did not pass`.
  The number of events in the chain (`count`) is not part of a pass, because it changes:
  - With a model key the adversarial review is a live model. Each change that it raises to
    tier T3 needs a second approval, which adds events. Without a key there is no review.
  - A change to the code can add or remove audit events.

  Runs from 2026-11-25 to 2026-11-30 without a model key ended at 308 to 311 events.
- `drift_check.py`: the last line is
  `RESULT: reconcile, keep and delegate each worked, and nothing owned by another tool showed as drift`.
- `pack_check.py`: the last line is
  `RESULT: every check of the pack <name> passed and the chain verifies`. In replay mode the
  line `explanation:` of the blank slate says `replay` when the pack has a recording of it
  (Paperboat) and `template` when it has none.
- `standing_approval_check.py`: the last line is
  `RESULT: an approver signed a standing approval through the API and the runbook ran under it`.
- `push_check.sh`: the last line is `RESULT: every check of the push passed`.
- `mcp_check.py`: the last line is `RESULT: every check of the MCP server passed`.
- `stale_plan.py`: the last line is
  `RESULT: both changes are on main and the objects pass git fsck`.

## Limits

- `nanos-check.sh` uses the nightly Nanos kernel on arm64 under QEMU. It says nothing
  about x86 or EC2. The core there has no AWS setting, so it proposes no deployment and no
  job runs in it.
- `gcp-core-boot-check.sh` proves the boot and the network of the core on one instance, Arm or with `--arch amd64` x86-64.
  The instance has no service account and no secret, so the core reads no settings, has no database and plans nothing.
- `aws-core-check.sh` replaces AWS with stand-ins. It says nothing about IAM, the trust
  policies of the roles, the session tags that a trust policy needs, Fargate start times,
  the network between a task and the core, or KMS. MinIO has no roles: each STS session has
  the rights of the MinIO user.
- `core-check.sh` runs the core as a process on this machine. It says nothing about Nanos.
  It looks for files only in the working directory, the home directory and the temporary
  directory of the core.
- `keycloak-signin-check.sh` runs Keycloak in Docker Desktop, which shows Keycloak the address
  of its own gateway and not the address of the browser. The rule "require SSL: external
  requests" is therefore checked only with the second Keycloak and `X-Forwarded-For`.
- `aws-bootstrap-destroy-check.sh` uses MinIO for S3 and a stand-in for STS and Parameter Store.
  It says nothing about IAM, KMS or the real AWS stacks, and the fixture does not own its
  bucket, so the bucket and the copy of the state of `00-bootstrap` stay in MinIO after the
  destroy. On AWS the destroy of `00-bootstrap` removes the bucket.

## AWS Emulator

[AWS Emulator](https://github.com/aws/aws-emulator) serves the AWS APIs on
`https://127.0.0.1:9297` with a certificate of its own and keeps its state in memory. AWS
publishes no image of it. `aws-emulator-check.sh` downloads the package of version 1.0.918
for arm64, checks its SHA-256 (the package was checked once with its GPG signature, key
`98BC F336 A3BE 53B7 34E9 67C5 2E5B F49B D940 F624`) and builds the image from
`awsemulator/Dockerfile`, the Dockerfile of the user guide. Telemetry is on by default: the
image and the check turn it off with `EMULATOR_TELEMETRY=off` and `--telemetry off`, and the
check fails when the log of the emulator does not say so. The emulator is one account,
`000000000000`, and the check stops when the calls reach another account.

### The settings of the checks

The core sends its AWS calls to a stand-in only when it starts with `--fake-aws`, and only
to an address on the loopback interface. Each setting below without the flag, or the flag
without `CLANKER_TEST_AWS_ENDPOINT`, stops the start, and Parameter Store cannot give any
setting that starts with `CLANKER_TEST_`.

| Setting | Meaning |
|---|---|
| `CLANKER_TEST_AWS_ENDPOINT` | The stand-in of Parameter Store, STS, ECS and Bedrock, `http` or `https` |
| `CLANKER_TEST_AWS_ENDPOINT_SSM`, `_STS`, `_ECS`, `_BEDROCK` | Another stand-in for one service. The check sends ECS and Bedrock to `fakeaws` |
| `CLANKER_TEST_AWS_CA_BUNDLE` | A PEM file. The core then trusts only these certificates, for the emulator |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` | With `--fake-aws`, the keys of the calls. Without them the core signs with fixed keys, which `fakeaws` takes |

### What the emulator does with the calls of S.R.C.

Probed with the AWS CLI and with OpenTofu (AWS provider 6.73.0) against 1.0.918. "Works"
means that the call does what the product needs. "Control plane" means that the API keeps
the resource and answers as AWS, but nothing runs behind it.

| Service | Result | Probe |
|---|---|---|
| STS | Works. Session tags, `TagSession` in the trust policy, and `aws:RequestTag` and `aws:PrincipalTag` conditions. The session keys start with `EMULATOR`, not `ASIA` | `aws sts assume-role --role-arn ROLE --role-session-name s --tags Key=clanker_env,Value=emu`, with and without `sts:TagSession` in the trust policy |
| IAM | Works, and the emulator evaluates the policies: an implicit deny, an explicit deny, AWS managed policies such as `ReadOnlyAccess`, permission boundaries and trust policies. Gap: `iam:PermissionsBoundary` is empty for `AttachRolePolicy`, `PutRolePolicy` and the other calls that change a role (the Service Authorization Reference lists the key for them), so a boundary that requires itself denies them. For the conditions see [Conditions of a policy](#conditions-of-a-policy) | `aws iam attach-role-policy` in a session of a role whose boundary denies it when `iam:PermissionsBoundary` is not that boundary, on a role that carries the boundary: `AccessDenied` |
| KMS | Works. The key policy is evaluated | `aws ssm get-parameter --with-decryption` in a session of a role that the key policy does not name: `AccessDenied` |
| SSM Parameter Store | Works, with SecureString parameters and a customer key | `aws ssm get-parameters-by-path --path /src/emu --with-decryption` |
| S3 | Works: versioning, encryption, `If-None-Match` for `use_lockfile`. Only path-style addresses, so the endpoint must be an IP address. S3 Control cannot be reached: the AWS SDK puts the account in its host name. The AWS provider tags a bucket with S3 Control, so the check answers S3 Control with `MethodNotAllowed` through `HTTP_PROXY`, and the provider then uses the tagging calls of S3 | `aws s3api put-object --if-none-match '*'` twice: `PreconditionFailed`. Without the answer, `tofu apply` of `00-bootstrap` fails with `lookup 000000000000.127.0.0.1: no such host` |
| EC2 | Control plane: VPC, subnets, NAT gateways, security groups, launch templates, `RunInstances`, volumes, snapshots, `RegisterImage`. An instance boots nothing | `aws ec2 run-instances --launch-template LaunchTemplateId=LT --subnet-id SUBNET` |
| Auto Scaling | Control plane. The group starts an instance from the launch template | `aws autoscaling create-auto-scaling-group --launch-template ... --min-size 1 --max-size 1` |
| ELBv2 | Control plane. A target in the group of the core is reported `healthy` although nothing answers `/healthz` | `aws elbv2 describe-target-health --target-group-arn TG` after phase 2 |
| ACM | Works: a DNS-validated certificate is `ISSUED` when its CNAME record is in the Route 53 zone | `aws acm request-certificate --validation-method DNS`, then `aws route53 change-resource-record-sets` with its record |
| Route 53 | Control plane: zones and records. The name servers of a zone are invented | `aws route53 get-hosted-zone --id ZONE --query DelegationSet.NameServers` |
| ECS | Control plane, with no evaluation of IAM: the planner can call `ecs:DescribeTasks`, which the boundary of the agent roles denies. A task has a stand-in for its container: it runs its command in a shell of the emulator that knows a short list of programs, so the runner cannot run. A task in a subnet without a route to the registry fails with `CannotPullContainerError`, as on AWS | `aws ecs run-task --launch-type FARGATE ...`, then `aws ecs describe-tasks` and `aws logs get-log-events` |
| ECR | `docker pull` works. `docker push` does not: the registry answers 405. A push through the ECR API (`InitiateLayerUpload`, `UploadLayerPart`, `PutImage`) works, but a layer cannot be larger than 128 MiB, and the runner image has a larger layer | `docker push 127.0.0.1:9297/REPO:TAG`: `the operation is unsupported`. `aws ecr upload-layer-part` past 128 MiB: `LimitExceededException` |
| RDS PostgreSQL | A PostgreSQL endpoint on a port of the range that needs TLS (`sslmode=require`), as RDS does. The SQL behind it is not PostgreSQL. The version list ends at 17.9 and 18.3: 30-data asks for 17.10. The instance reports the port of its local endpoint, so each apply changes the port back to 5432 | `aws rds create-db-instance --engine postgres --engine-version 18.3 ...`, then `psql "sslmode=require"`: `CREATE TABLE` with `'{}'::jsonb` and `pg_advisory_xact_lock` fail |
| EKS | Control plane, and a Kubernetes API that takes `aws eks get-token` tokens. It has no node, a pod stays `ContainerCreating`, and `storage.k8s.io` is not served | `aws eks update-kubeconfig`, then `kubectl run` and `kubectl get pod` |
| CloudWatch Logs | Works | `aws logs put-log-events`, then `aws logs get-log-events` |
| Bedrock Runtime | `Converse` answers every prompt with the fixed text "No language model runs in this emulator", and only for the models of its list, which has no Claude 5.5 profile | `aws bedrock-runtime converse --model-id us.amazon.nova-lite-v1:0 ...` |

### Conditions of a policy

Probed against 1.0.918 with a `Deny` statement whose condition cannot hold, in a session of a
role that has `AdministratorAccess`. In AWS a condition on a key that the request does not have
is false for most operators. The emulator differs:

| Service | What the emulator does with a condition |
|---|---|
| IAM, S3, KMS, Secrets Manager, SSM `GetParameter*`, STS | It evaluates the keys that it gives: `aws:PrincipalTag`, `aws:RequestTag`, `aws:TagKeys`, `aws:ResourceTag` of a tagged resource, `iam:PolicyARN`. A condition on a key that it does not give, such as `aws:ViaAWSService`, makes the whole condition of the statement true, even when another of its keys does not match |
| EC2, EKS, RDS, CloudWatch Logs | Each condition counts as true, also on a tag that the resource has, in an `Allow` and in a `Deny`. The resource ARNs of a statement are evaluated, except for the calls on an RDS DB subnet group (`CreateDBSubnetGroup`, `AddTagsToResource` on a subnet group), which are evaluated on the resource `*` |
| EFS, Elastic Load Balancing, ECR, ECS, SSM `PutParameter` | No evaluation of IAM: a `Deny` without a condition does not refuse the call |
| All | It gives neither `aws:PrincipalArn` nor `aws:ViaAWSService` |

So `aws-emulator-scope.sh` proves the statements by name and path (S3, IAM, EKS, RDS, CloudWatch
Logs, Secrets Manager) and the tag conditions of IAM and Secrets Manager. For EC2 a refusal
proves only that a statement names the action and the resource: the emulator would refuse the
resources of the environment as well. `aws-emulator-check.sh` therefore runs the layers without
the statements of `clanker-<env>-scope-tags`, and `tofu test` of `00-bootstrap` checks those
statements. The statement of the scope for RDS names the subnet group `clanker-<env>`, so the
emulator refuses `CreateDBSubnetGroup` to the apply of `30-data`; the check accepts that one
refusal and prints a `WORKAROUND` line, and `aws-emulator-scope.sh` makes the subnet group of
the environment as the administrator.

No call on the path of S.R.C. answered 501.

### How far the check gets, and what stands in

- The home stack applies in both phases, also Keycloak as an ECS service and the auto
  scaling group of the core. `ops` cannot make an image in the emulator: the check registers
  an image from a snapshot and tags both as the installer does.
- The check does not run `clanker install --cloud aws`. On the machine of the first run it
  stopped at step 1, because `ops` was not installed. From the code, the later steps also
  need what the emulator does not give: step 2 checks the delegation of the zone with public
  DNS, step 4 requests Keycloak by its name in public DNS, step 5 uses `docker push` (405
  above), step 7 runs `ops`, which has no setting for an endpoint, and step 10 needs the name
  of the core in public DNS. The check runs the same
  files and commands in the directory of the installer instead, and
  `clanker uninstall --cloud aws` runs as it is. So the emulator exercises the guard of the
  plan of the removal and the proof that nothing is left, but not the preflight or the guard
  of the two applies; unit tests and `web/scripts/setup-aws-survey-check.mjs` cover those
  against stand-ins.
- The core runs on this machine with the session of the role of the core, which the check
  gets by adding the user of the emulator to the trust policy of that role (there is no
  metadata service). The emulator then evaluates the policy of the role of the core, the key
  policy of its settings and the trust policies of the agent roles.
- Stand-ins: a PostgreSQL container for the database of the core, `fakeidp` for Keycloak,
  `fakeaws` for the runner tasks (Docker, in the network of the emulator, with its address
  and certificate) and for Bedrock. The check writes the database URL, the issuer and the
  public URL over the values of the home stack in Parameter Store.
- The blank-slate work item plans and applies `10-network` and `20-cluster` with the real
  stacks, after the boundary workaround above. The apply of `30-data` fails: the EKS API has
  no storage classes, and RDS has no PostgreSQL 17.10. Layers 40 and 50 need a cluster that
  runs pods. kind as that cluster was not tried: its API server would need a webhook that
  takes the tokens of `aws eks get-token`, and the database job of 40-platform would need a
  real PostgreSQL behind the address of RDS. Paperboat does not run.
- The removal found two defects, now fixed: a deleted ECS cluster counted as left (#202),
  and a second run of the removal failed when the first had destroyed the layers (#204).

## The realm file

`internal/setup/stack/keycloak-realm.json` holds no secret. The binary carries it for the
installer. When Keycloak imports it, it replaces `${NAME}` with the environment variable
`NAME`: `CLANKER_PUBLIC_URL`, `CLANKER_OIDC_CLIENT_SECRET`, `CLANKER_ADMIN_EMAIL`,
`REALM_APPROVER_EMAIL`, `REALM_ADMIN_PASSWORD` and `REALM_APPROVER_PASSWORD`. Set all six:
Keycloak keeps a placeholder whose variable is not set as literal text, so a missing client
secret becomes the known text `${CLANKER_OIDC_CLIENT_SECRET}`. Keycloak imports a realm only when it does not exist yet.
The home stack of AWS (`internal/setup/stack/aws`) imports the same realm and refuses a
placeholder that it gives no value, so `keycloak-signin-check.sh` adds its third person with
`kcadm` and not in the realm file.

The home stack on AWS (`internal/setup/stack/aws`) imports the same file through its input
`keycloak_realm`. Its plan fails when the realm reads a variable that the container does not
get, and its container stops when such a variable is empty.

- The approvals go through the API with the user header. This is the demo identity, not a
  sign-in. A person must test an approval from the dashboard or the iOS application.
- `fresh-run.sh` deletes the demo. It stops when the destroy fails, so it does not throw away
  the state of an environment that still exists.
