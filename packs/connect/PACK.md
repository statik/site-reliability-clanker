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
   storage. The script deactivates a key in a trap when it exits. On kind the server did
   not stop on SIGTERM, and Kubernetes killed it at the end of the grace period of 120
   seconds, so that trap probably does not run: a key can then use an activation at each
   restart and upgrade. Posit recommends the file: it needs no network and no
   deactivation.

A new licence: change the setting, start the core again, apply a change of `40-platform`,
then restart the server with the runbook `restart-component`. The startup script reads the
licence only when the server starts.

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
  that URL as `CONNECT_SERVER_ADDRESS` from the ConfigMap `connect-platform`.
- Sign-in is with passwords, the default of the chart. While no user exists, anyone who
  reaches the route can register, and the first user is the administrator. Make that user
  right after the install.

## Health and version

| Check | Path | Why |
|---|---|---|
| `ping` | `/__ping__` | The probe of the chart and of the image. It answers 200 also without a valid licence |
| `settings` (primary) | `/__api__/v1/server_settings/public` | Public, and it reads the database: it tells whether a first user can register. It answers 402 without a valid licence |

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

Posit says a backup has the database and the data directory, taken while Connect is
stopped; the data directory holds the key without which the encrypted settings in the
database cannot be read.

- The runbook `db-backup` (T1) dumps the database `connect` to the backup volume of the
  database on the local target and checks the dump. It does not stop Connect. On a cloud
  the database is outside the cluster and the runbook stops with a message: RDS keeps its
  automatic backups.
- No runbook backs up the data directory: the identity of the runbooks has no right on
  the claim. On kind it is a directory of the node; on AWS it is EFS, and the platform has
  no backup policy for it yet. Until then a person backs it up with the file system.
- Restore, by a person: stop the server (`replicas` 0), restore the dump into the database
  `connect`, restore the data directory of the same time, start the server with the
  release that made the backup.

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
  stop on SIGTERM: Kubernetes stopped it after the grace period of 120 seconds.
- `db-backup` dumped 889 objects. A restore of the dump into a scratch database had the
  107 tables of the live database.
- The upgrade to 2026.11.1 installed chart 0.21.6, the new server ran and checked its
  schema, and the core read the version 2026.11.1. The canary failed on the status 402,
  and the work item ended `Failed` with `rollback.refused`, because the record says
  `schema_change: true`.

These need a valid licence and did not run: the checks and the canary passing, a key
(its activation calls the licence service of Posit, and whether the image deactivates it
when the pod stops was not seen), the upgrade passing its canary, the first user, content
that runs as a Job (with an execution environment), and a full restore with the data
directory.
