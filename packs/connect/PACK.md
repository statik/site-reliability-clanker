# The Posit Connect pack

Posit Connect publishes the work of R and Python users: Shiny applications, APIs,
documents and notebooks. This pack installs it with Posit's published Helm chart and
images. Connect does not run without a licence, which a person gives when the pack is
installed. Issue #316 has the decisions.

## What the pack installs

| Part | Source | Pinned by |
|---|---|---|
| Chart `rstudio-connect` 0.21.5 (Connect 2026.11.0) and 0.21.6 (2026.11.1) | The chart repository `https://helm.rstudio.com` | The exact version, and the `digest` of the index as a record of the archive (Helm does not check it) |
| Server image `posit/connect:<version>` | Docker Hub | The digest of the image index (amd64 and arm64) |
| Init container of each content job `posit/connect-content-init:<version>` | Docker Hub | The digest of the image index |

The release records in `releases/` set the tag and the digest of both images. The tag
`<version>` is the standard image on Ubuntu 24.04; it has the same digest as
`<version>-ubuntu-24.04`.

## The licence

Posit says that Connect requires a product licence, and offers a trial licence on request.
The server starts no trial by itself. On kind, with a licence file that was not valid, the
server started, logged "Unable to obtain a valid license" and "We were unable to start a
trial on this machine", and answered every page and API with the status 402 except
`/__ping__`. So the primary check fails, and the canary of the first deployment fails.

A person gives one of two inputs (`deploy.inputs`, one group):

| Input | Setting of the core | Content |
|---|---|---|
| Licence key | `CLANKER_PACK_CONNECT_LICENSE_KEY` | The key, one line |
| Licence file | `CLANKER_PACK_CONNECT_LICENSE_FILE` | The `.lic` file in base64 on one line, for example `base64 < FILE \| tr -d '\n'` |

On the local target the setting goes into `secrets.env` of the data directory, a file that
only file permissions protect: it is not encrypted (the wizard writes it with mode 0600).
On AWS it is a SecureString parameter below the parameter path of the core, encrypted with
its KMS key; a parameter of the standard tier holds 4 KB, one of the advanced tier 8 KB.

How the value travels, and where it is not:

1. At its start the core reads the setting. Without one of the two settings it does not
   start, and its error names both. It gives the value, the base64 form and each line of a
   file to the scrubber.
2. Each job gets the variable `pack_inputs`, which `40-platform` declares as ephemeral, and
   `pack_inputs_revision`, an HMAC of the value with the signing key of the broker. The
   plan file and the state hold the revision, not the value. The log of a job
   specification names the variables without their values.
3. `40-platform` writes the Secret `connect-inputs` with the write-only argument `data_wo`.
4. The Connect pod reads the key `license-key` as `PCT_LICENSE` and mounts the key
   `license-file` as `/etc/connect-inputs/license.lic`. Both are optional, because only one
   of them is in the Secret. The chart gets no licence value, so the Helm release holds
   none.
5. The startup script of the image activates a key with the licence service of Posit (it
   needs outbound HTTPS), or copies the file into the data directory on the shared
   storage. The script deactivates a key in a trap when it exits.

### A licence key when the pod stops

Each pod is a new machine for the licence service, so a key that is not deactivated when
its pod stops keeps one activation in use. The startup script of the image
(`posit-dev/images-connect`, `connect/2026.11/scripts/startup.sh`) runs Connect as its
child and runs `license-manager deactivate`, up to four times, in a trap when it exits.
In the chart that script is the first process of the container. Bash there has no handler
for SIGTERM and ignores it, so Kubernetes killed the server at the end of its grace period
and the trap never ran: in a container on Docker, the script did not stop on SIGTERM in 20
seconds and was killed (exit status 137).

The pack therefore starts `start.sh` of the ConfigMap `connect-start` (the chart value
`extraObjects`) in place of the script of the image, after `prestart.bash` of the chart.
`start.sh` runs the script of the image as its child and, on SIGTERM, sends SIGTERM to the
process `connect`. Connect stops, the script of the image ends, and its trap deactivates
the key. The chart has no value for a preStop hook, so the pack cannot add one. The grace
period stays 120 seconds (`pod.terminationGracePeriodSeconds`), for the four calls to the
licence service.

- A clean stop deactivates the key: a delete of the pod, `restart-component`, an upgrade
  (strategy `Recreate`), `data-backup` and `restore`, and a drain of the node.
- When Connect crashes, the script of the image ends too and its trap deactivates the key;
  the container then starts again and activates it again.
- The key stays active when the container gets no SIGTERM or no time: a kill at the end
  of the grace period, an out-of-memory kill of the container, or the loss of the node.
  Posit support can then free the activation.

Posit recommends the licence file for containers: "there is no need to worry about
deactivation when the container is terminated", and the file needs no network. Give the
file when you have one.

A new licence: change the setting and start the core again. At its start the core sees
that the revision of the inputs of Connect is not the one that the last apply of
`40-platform` wrote, and opens the work item "Apply the new inputs of Posit Connect"
(`docs/PACKS.md` D.4). It needs the approvals of its tier. It applies `40-platform`, where its
plan may change only the Secret `connect-inputs`; then it runs `restart-component` for the
server, because the startup script reads the licence only when the server starts; then it
applies `50-app`, where its plan may change only the module of Connect; then it verifies
Connect. Without a standing approval of `restart-component` the run waits for a decision,
and the work item goes on before the restart.

## How content runs

Content runs off the host of the server: Connect starts a Kubernetes Job for each process
of content (`backends.kubernetes`, the default of the chart). The Job mounts the data
directory, so it needs the claim `connect-shared`. A claim is in one namespace, and the
platform makes it in the namespace of the application. So the Jobs run in the namespace
`connect`, not in a namespace `connect-workloads`; the pack does not ask for one.

- The chart makes a Role in `connect` for the service account `connect`: jobs, pods,
  `pods/exec`, `pods/attach`, services and endpoint slices. It has no rule on secrets. It
  makes no ClusterRole, because the Services of the content are of type `ClusterIP`.
- The pod spec of a Job comes from Connect and the chart, not from the person who
  publishes. That is why a Job can run beside the Secret `connect-db`; Coder's workspaces
  can have any pod spec, so they have their own namespace.
- Local execution, the other mode of the chart, needs a privileged container. The pack
  does not use it.
- The pack declares no execution environment. An administrator adds the images of the
  content (Posit publishes `ghcr.io/posit-dev/connect-content`) in the dashboard of
  Connect before content can run. Those images are not pinned by the pack.

## Database, storage, route

- The database `connect` with its own role `connect`, which is not a superuser
  (`platform/CONTRACT.md`, `40-platform`). The values build `CONNECT_POSTGRES_URL` from
  the keys of `connect-db` without the password, and give the password as
  `CONNECT_POSTGRES_PASSWORD`. Connect needs PostgreSQL 13 to 17, a database that exists
  and the right to make tables; the role owns its database.
- The data directory is on the `ReadWriteMany` claim `connect-shared`: EFS on AWS, the
  shared volume of `30-data` on kind. It holds the content bundles, the key of the
  encrypted settings and, with a licence file, the licence.
- The route has the host name `connect.<app_domain>` and no request timeout. Connect gets
  that URL as `CONNECT_SERVER_ADDRESS` from the ConfigMap `connect-platform`. Its backend
  is the Service `connect-route` of the extras chart, not the Service `connect` of the
  chart (see "The first administrator").

## The first administrator

Sign-in is with passwords, the default of the chart. Posit's docs say:

- While Connect has no user, it lets anyone make the first user, who becomes
  administrator, also with self-registration off: `POST /__api__/v1/users` makes the first
  user with no API key ("For password authentication, you can use this endpoint without an
  API key to create the first user. The first user will be an administrator."). The
  hardening checklist says to make that account before people can reach the server.
- The bootstrap endpoint (`POST /__api__/v1/bootstrap` with a JWT signed by
  `Bootstrap.SecretKey`) makes an administrator with an API key and no access to the
  dashboard, and Posit says that this "will fail if Connect is configured with password
  authentication without email sending": that administrator cannot confirm the accounts
  that come later. This pack sends no email, so it does not use the bootstrap.
- `GET /__api__/v1/server_settings/public` needs no user. Its field `self_registration`
  is true only "when password authentication is enabled and self-registration is
  configured, or when no users exist yet".

So the pack makes the first user itself, before the route has a backend:

1. The input `admin-password` of the manifest has the kind `generated`: the core makes its
   value from the signing key of its broker (`internal/packinputs`), and `40-platform`
   writes it into `connect-inputs` beside the licence. No plan, state, log or Helm release
   holds it. Nobody gives it.
2. The values turn self-registration off (`Password.SelfRegistration = false`), so
   `self_registration` is true exactly while no user exists.
3. The Job `connect-first-admin` of the extras chart is a pre-install and pre-upgrade
   hook. It reaches Connect through the Service `connect` in the namespace. While
   `self_registration` is true it makes the user `admin` (email `admin@example.com`) with
   that password through `POST /__api__/v1/users`. Then it reads the public settings
   again and fails unless a user exists. When a user exists it changes nothing.
4. The route of the pack sends its requests to the Service `connect-route`, which is a
   normal object of the extras chart: Helm makes it only after the hook succeeded. Until
   then the route has no backend, and the gateway answers each request with 500.

Without a valid licence Connect answers 402, the Job fails at once, the apply of `50-app`
fails, the extras release is uninstalled (it is atomic), and the route keeps no backend.
When the person then gives a valid licence and starts the core again, the work item of the
new inputs writes it, restarts the server and applies `50-app`, which installs the extras
again and runs the Job with the valid licence (`docs/PACKS.md` D.4).

A pod in the namespace `connect` can reach the Service `connect` before the Job ran. Only
the pods of this pack run there: the server, its content Jobs and the data pod.

A person reads the password in two ways:

- `clanker password --pack connect` prints it, from `broker.key` of the data directory on
  the local target (`--data DIR`), or with `--cloud aws --env NAME` from the state of the
  home stack on this machine. It needs no sign-in to AWS and prints nothing else.
- The dashboard, for an admin: the Applications panel of the Overview has "Show the
  sign-in of Posit Connect", which loads the password into a password field with Show and
  Copy (`POST /api/v1/environments/{env}/packs/connect/credentials`). The audit event
  `pack.credentials_read` names who read it.

The core makes the same value again from the signing key at each start; it stores no copy.
When the person changes the password in Connect, the value of the core is the old one.

## Health and version

| Check | Path | Why |
|---|---|---|
| `ping` | `/__ping__` | The probe of the chart and of the image. It answers 200 also without a valid licence |
| `settings` (primary) | `/__api__/v1/server_settings/public` | Public, and it reads the database: it tells whether a first user exists. It answers 402 without a valid licence |

The checks go through the route, so both fail while the route has no backend, before the
first administrator exists.

The version is the tag of the image of the server, from the collector (`app_version`
`image`). It does not depend on a request that needs a user or a licence.

The access log of Connect goes to standard output, the default of the chart. The 120
lines of a debug session are therefore mostly the requests of the checks. A licence that
is not valid shows there as the status 402; the line "Unable to obtain a valid license" is
near the start of the log.

## Upgrade and rollback

Connect migrates its database at each start, and Posit does not support a downgrade: once
a release ran, the environment does not work with an older one. Each record says
`schema_change: true`, so a failed upgrade goes to a person and no automatic rollback
runs. The strategy is `Recreate`: the old pod stops before the new one starts, so two
servers never migrate at once, and a key is activated once. Take a backup before an
upgrade.

## Backup and restore

Posit says a backup has the database and the data directory from the same time, taken
while Connect is stopped ("Do not perform a back up operation while Posit Connect is
running"). The data directory holds the key of the encrypted settings, `db/secret.key`:
without it Connect cannot read the encrypted settings and records of its database.

The data pod `connect-data-0` (the StatefulSet `connect-data` of the extras chart) mounts
the claim `connect-shared` at `/data` and runs no program of its own. It runs as root, to
read and restore the files with their owners and modes, and has no token of a service
account. The runbook identity may exec into this pod and into no other pod of the
namespace (`platform/CONTRACT.md` section 4): not into the server, whose environment has
the licence and the password of the database. So the runbooks reach the data directory
also while the server is stopped.

| Runbook | Tier | What it does |
|---|---|---|
| `db-backup` | T1 | Dumps the database `connect` to the backup volume of the database, while the server runs. For a quick dump before an upgrade |
| `data-backup` | T1 | Stops the server, dumps the database to `/backups/connect-<time>.dump` and archives the data directory to `/backups/connect-data-<time>.tar.gz` with the same time, with its SHA-256 beside it, checks both, starts the server again (also when a step fails) and applies the retention policy of the backup volume |
| `restore` | T2 | Restores the newest pair of `data-backup`, with the server stopped: it checks the SHA-256, unpacks the archive beside the data directory, restores the dump in one transaction (`DROP OWNED BY connect`, then the objects of the dump as the role `connect`), puts the unpacked files in place of the data directory and starts the server. A broken archive or a failed restore of the database changes nothing. Run it with the release of Connect that made the backup |
| `restore-drill` | T1 | Proves that the newest pair restores, with no change to Connect: the dump into a scratch database, which must have the tables that the dump lists, and the archive into a scratch directory of the data pod, which must have the entries of the archive and the key `db/secret.key` of the server. Then it removes both |

The archive holds the licence file and the key of the encrypted settings, so no runbook
prints its file names; the outputs are paths and numbers. The backups are on the backup
volume of the database of the local target, beside its dumps, and only root of the
database pod can read an archive. On its way an archive passes through a file of the job,
in a temporary directory that only the user of the runner can read, which the job removes.
The runner needs free space for one archive there.

On a cloud the three runbooks stop with a message before they change anything: the
database is outside the cluster, and the platform has no backup volume. On AWS the data
directory is on EFS, and no layer gives that file system a backup policy yet. An EFS backup
(AWS Backup) costs money in the account, so it waits for the owner's approval. Until then
RDS keeps the automatic backups of the database, and the data directory has none.

## What ran on kind, and what needs a real licence

These ran on kind on 2026-12-02 with no licence, and then with a licence file that is a
random marker (`docs/HANDOFF.md`, "Application packs"):

- With no setting, `clanker up --pack packs/connect` stopped before it started anything,
  with the message of `docs/PACKS.md` section D.3.
- With the marker file, `40-platform` wrote `connect-inputs`. The plan log showed
  `data_wo = (write-only attribute)` and the revision. The state files, the logs, the text
  columns of the database of the core, the audit events and the Helm releases did not
  hold the marker. A plan of `modules/shared/platform` with a marker input had it neither
  in `tofu show -json` (which the core keeps) nor in the plan file. The server read the
  file, copied it into the data directory and refused it.
- The server connected to its database with the role of the pack and the URL without a
  password, migrated the schema, used the claim for its data directory and the
  Kubernetes backend for content, and took its address from the route.
- The core read the version 2026.11.0 from the tag of the image. `ping` passed and the
  canary failed on the status 402 of `settings`, so the blank slate ended `Failed`. The
  incident that followed ran `restart-component`, which succeeded. The old pod did not
  stop on SIGTERM: Kubernetes stopped it after the grace period of 120 seconds (this was
  before `start.sh`).
- `db-backup` dumped 889 objects. A restore of the dump into a scratch database had the
  107 tables of the live database.
- The upgrade to 2026.11.1 installed chart 0.21.6, the new server ran and checked its
  schema, and the core read the version 2026.11.1. The canary failed on the status 402,
  and the work item ended `Failed` with `rollback.refused`, because the record says
  `schema_change: true`.

These ran for issue #325 on 2026-12-03, on kind with the marker file and in Docker:

- The image 2026.11.1 in Docker, unlicensed: `docker stop` with 20 seconds waited the 20
  seconds and killed the script of the image (exit status 137). With `start.sh` as the
  command, a licence key in `PCT_LICENSE` and a stand-in for `license-manager` that logs
  its calls, `docker stop` took less than a second, the log had "Deactivating license
  ...", and the stand-in got `deactivate` after `activate` and `verify`.
- On kind `start.sh` is the first process of the pod, with the script of the image and
  then `connect` below it. A delete of the pod took less than a second, where it took the
  grace period of 120 seconds before; the log had the line of `start.sh`.
- The data pod `connect-data-0` ran. The runbook identity could exec into it and not into
  the server pod.
- The core ran the first `data-backup`, which failed: kubectl exec lost the archive that
  another kubectl exec wrote into its standard input through a pipe, so the scripts now
  pass the archive through a file of the job. The fixed scripts then ran with the token
  and the rights of the runbook identity, with the targets of the environment:
  - `data-backup` stopped the server, dumped 889 objects, archived 22 entries with the key
    of the encrypted settings and the licence file, started the server again and wrote
    the outputs, in 15 seconds. The archive and its SHA-256 have mode 0600.
  - With the data pod scaled to 0, `data-backup` failed after the dump, removed the dump
    and started the server again.
  - `restore-drill` restored the 107 tables of the dump into a scratch database and the 21
    entries of the archive into the scratch directory, found `db/secret.key` equal to the
    key of the server, and removed both. With a changed SHA-256 it failed.
  - After a marker file in the data directory and a marker table of the role `connect`,
    `restore` took 11 seconds: the marker file and the marker table were gone, the 107
    tables and the owners and modes of the files were back, the key was the same, and the
    server started.

These need a valid licence and did not run: the checks and the canary passing, a real key
(its activation and its deactivation call the licence service of Posit), the upgrade
passing its canary, the first user, content that runs as a Job (with an execution
environment), and a restore that brings back published content.
