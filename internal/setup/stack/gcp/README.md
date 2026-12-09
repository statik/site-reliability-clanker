# Home stack on Google Cloud

This OpenTofu root module creates the home of the control plane on Google Cloud: everything
that must exist before layer `10-network`. It is the counterpart of `../aws` (#388, slice 3).
It is not a layer of `platform/CONTRACT.md`, and it is not in `platform/`, so the forge of
the control plane does not get it. The binary carries it (`internal/setup/stack`), and the
installer applies it from a copy.

Phase 1 is everything but the core. Phase 2 (slice 4) adds the core: its template and its
managed instance group of one, with the image that the installer imports from the release
(`core_image`). Phase 2 also adds the runners (slice 6): a Cloud Run job for each identity,
with the runner image that the installer copies from the release (`runner_image_digest`).

It has one local state. The owner keeps it: it holds the database password, the client
secret, the passwords of the two Keycloak users and the signing key of the broker. Put it at
a path that only the owner can read:

```
tofu init -backend-config=path=<directory with mode 0700>/home.tfstate
```

## What it creates

The stack uses the existing network and subnet of the person. It adds to that network only
the proxy-only subnet, Cloud Router with Cloud NAT and six firewall rules. Every name starts
with `clanker-<env>-core`. The agent identities of `00-bootstrap` can touch no such name
(`platform/stacks/gcp/README.md`, "Scope").

| Part | Resources |
|---|---|
| APIs | Vertex AI (for the models of the core), Artifact Registry, Cloud Asset, Certificate Manager, Compute Engine, Cloud DNS, IAM, IAP, Cloud Run (for the runners), Secret Manager and Cloud SQL Admin. A removal leaves them enabled |
| Service accounts | `clanker-<env>-core`, the core and the broker principal of `00-bootstrap`. `clanker-<env>-core-idp`, Keycloak. In phase 2, a runner account for each runner, with no role (see "The runners"). None has a key |
| Model | The custom role `clanker_<env>_core_model` with the one permission `aiplatform.endpoints.predict`, which the core has on the project, to call Gemini on the OpenAI-compatible route of Vertex AI. Not the role Vertex AI User, which can also create and deploy models, endpoints and jobs that cost money. A role that a removal deleted keeps its ID for some days, and the provider undeletes it when the environment is installed again |
| Settings | One Secret Manager secret for each setting of the core, `clanker-<env>-<NAME>` (see below), and three for Keycloak, `clanker-<env>-core-idp-<NAME>`. The replicas are in the region. Each secret has one accessor: the core, or Keycloak. The core also has `roles/secretmanager.viewer` on the project, because Secret Manager checks the list of secrets on the project: it shows names and metadata, never a value. The three secrets of the settings of the Slack app have no version, and the core writes them itself with the custom role `clanker_<env>_core_settings`, which holds `secretmanager.versions.add`, `secretmanager.versions.list` and `secretmanager.versions.destroy` and is granted on those three secrets only. The role Secret Version Manager would also enable and disable versions, read their metadata and start a rotation |
| Database | Cloud SQL for PostgreSQL 18, edition `ENTERPRISE`, `database_tier` (`db-g1-small` for a test environment, `db-custom-1-3840` for production), one zone, 10 GB SSD that grows by itself up to 100 GB. No IPv4 address and no private services access: a Private Service Connect endpoint (an internal address and a forwarding rule `clanker-<env>-core-db` in the subnet) to the service attachment of the instance, which allows this project only. TLS is required (`ENCRYPTED_ONLY`). `database_backup_days` daily backups (7 by default) and 7 days of the log for point-in-time recovery. Deletion protection in Cloud SQL and in OpenTofu. A final backup at the deletion, kept for 30 days. The flags of the parameter group on AWS (see `database.tf`) |
| Registry | Artifact Registry `clanker-<env>-core` for the release images (`image_registry`), with the runner index in `<image_registry>/runner`, which removes an image one day after it lost its tag. The images that a tagged index lists stay: a cleanup policy does not delete an image that a parent manifest names. A remote repository `clanker-<env>-core-quay` of `https://quay.io`, through which the VM of Keycloak pulls its image. Only the service account of Keycloak may read it |
| Load balancer | A regional internal Application Load Balancer on an internal address of the subnet: the proxy-only subnet `clanker-<env>-core-proxy` (unless `proxy_subnet_exists`), the forwarding rule on port 443, the HTTPS proxy with the SSL policy `MODERN` and TLS 1.2 or later, and the URL map. The URL map sends `src-<env>.<dns_domain>` to the backend service of the core and `src-<env>-idp.<dns_domain>` to Keycloak. It redirects the exact path `/` of the Keycloak name to the dashboard (302, #228), and another name to the dashboard. The backend service of the core has its health check on `/livez`, port 7070, and no backend until the group of the core joins it |
| Names | A public Cloud DNS zone `clanker-<env>-core` for `dns_domain`, with the A records of the two names to the address of the load balancer. A regional Google-managed certificate of Certificate Manager for both names, with one regional DNS authorization of the type `PER_PROJECT_RECORD` for each name and its CNAME record in the zone |
| Keycloak | Keycloak 26.8.2 on one VM `clanker-<env>-core-idp`: an `e2-small` of Container-Optimized OS in the first zone of the region, a Shielded VM with no external address, OS Login and no SSH key of the project, as the service account of Keycloak. `keycloak-vm.sh` starts the container at each boot: the image index of the home stack on AWS by its digest (it has linux/amd64) with the secrets that it reads from Secret Manager. The file database is on the persistent disk `clanker-<env>-core-idp-data` (10 GB). The unmanaged instance group `clanker-<env>-core-idp` holds the VM, and the backend service of Keycloak (HTTP, the named port 8080) has the health check `clanker-<env>-core-idp`, which asks for the discovery document of the realm |
| Egress | Cloud Router and Cloud NAT `clanker-<env>-core` for the subnet only (unless `nat_exists`), with automatic addresses |
| Images | The bucket `clanker-<env>-core-<project>` in the region, through which the installer imports the disk image of a release: uniform access, public access prevented, no soft delete, and Cloud Storage deletes an object after a day. The stack grants no role on it |
| Core (phase 2) | The regional instance template `clanker-<env>-core-*` and the zonal managed instance group `clanker-<env>-core` of one VM in the zone of Keycloak, see below |
| Runners (phase 2) | The Cloud Run jobs `clanker-<env>-core-<identity>` and their runner accounts, see below |
| Firewall | `clanker-<env>-core-iap-relay`: from `35.235.240.0/20` (IAP TCP forwarding) to TCP 8443, the relay port of the core. `clanker-<env>-core-lb`: from the ranges of the health checks (`35.191.0.0/16`, `130.211.0.0/22`) and the proxy-only subnet to TCP 7070. Both target only the service account of the core. `clanker-<env>-core-idp`: the same sources to TCP 8080, the target is only the service account of Keycloak. No rule admits SSH. Three egress rules for the network tag `clanker-<env>-core-runner` of the runner jobs: at priority 10, `clanker-<env>-core-runner-lb` allows TCP 443 to the address of the load balancer only, and `clanker-<env>-core-runner-apis` allows TCP 443 to `199.36.153.8/30` and `199.36.153.4/30`, the ranges of Private Google Access; at priority 11, `clanker-<env>-core-runner-deny` denies every other address |

The provider puts the labels `clanker_env = <env>` and `clanker_layer = home` on each
resource that has labels (`default_labels`). The Cloud SQL instance gets them as
`user_labels`, because the provider gives it no default labels. Service accounts, IAM
members, secret versions, subnetworks, routers, firewall rules, health checks, backend
services, instance groups, managed instance groups, URL maps, proxies, SSL policies and DNS
records have no labels. The Cloud Run jobs of the runners carry them. The VM of Keycloak, its boot disk and its data disk carry them; their
names start with `clanker-<env>-core`. The template of the core carries them, and puts them on
its boot disk; the group puts them on its VM (`all_instances_config`). The installer gives the
image of the core the label `clanker_env`.

### The core

Phase 2, when `core_image` is the image that the installer imported
(`projects/<project>/global/images/<name>`):

- The regional instance template: `e2-small`, x86-64, the image on a boot disk of 10 GB
  `pd-balanced`, `nic_type` `VIRTIO_NET` in the subnet, no external address, the service
  account of the core with the scope `cloud-platform`. The x86-64 image of the release
  (`clanker-core-gcp-amd64.tar.gz`) asks for virtio-net, because the gVNIC driver of Nanos
  0.1.55 brings up no network (nanovms/nanos#2209). It boots without UEFI, so the VM is not a
  Shielded VM: an organization that enforces `compute.requireShieldedVm` refuses it, and step
  2 of the installer stops before anything is created.
- The metadata has one attribute: `clanker-env`. The core reads every other setting from
  Secret Manager, also `CLANKER_RELAY_ADDR` and `CLANKER_RELAY_TARGET`: one place for the
  settings, which only the account of the core reads, and the image is the same for each
  installation.
- The zonal managed instance group `clanker-<env>-core` of one VM in the zone of Keycloak,
  with the named port `http` on 7070, joins the backend service of the core. Its autohealing
  asks the health check of the core (`/livez` on 7070) and recreates a VM that fails it three
  times after an initial delay of 300 seconds, or that stops: Nanos powers the VM off when the
  core ends. The core answers `/livez` from its boot while it makes progress.
- A new template, such as a new image, replaces the VM with `max_surge` 0 and
  `max_unavailable` 1, as the group on AWS does: the writer lock of the database admits one
  core. `core_update_type` is `PROACTIVE` in phase 2. Phase 1 of a run on an installation
  gives the image of the last phase 2 that passed and `OPPORTUNISTIC`, so that a new template
  of a new release replaces the core once, in phase 2.
- The apply waits until the VM runs and the group is stable (`wait_for_instances`).

### The runners

Phase 2, when `runner_image_digest` is the digest of the runner index that the installer
copied to `<image_registry>/runner` (`runner.tf`):

- One Cloud Run job `clanker-<env>-core-<identity>` and one runner account for each identity
  of the broker: `planner` (`clanker-<env>-core-rp`) and `applier-<layer>` for each layer
  above `00-bootstrap` (`clanker-<env>-core-r10` to `clanker-<env>-core-r50`). An ID token
  proves the account, not the execution, so each identity has its own job and account.
- A runner account has no role. Any program of a job can get the token of its account from
  the metadata server; the runner gets the credential of its job from the core.
- The core has `roles/run.jobsExecutorWithOverrides` and `roles/run.viewer` on each job, and
  no role on the runner accounts: Google asks for `iam.serviceAccounts.actAs` to attach an
  account to a job, which the person does, and not to execute the job
  (https://cloud.google.com/run/docs/configuring/jobs/service-identity,
  https://cloud.google.com/run/docs/execute/jobs).
- Each job runs the image by its digest in gen2, with 1 vCPU and 2 GiB, one task, no retry
  and a task timeout of 75 minutes, which the core shortens for each job with an override.
  It sets no command: the entry point of the image runs, as on Fargate.
- Direct VPC egress puts each task in the subnet with `PRIVATE_RANGES_ONLY`: the traffic to
  the load balancer goes through the network, the rest does not. The subnet must be /26 or
  larger, and step 2 of the installer checks it. An organization policy
  `run.allowedVPCEgress` that does not allow `private-ranges-only` stops step 2.
- In the network, a runner reaches the load balancer on 443, and through it the core, and
  nothing else of the network. The planner runs the code of a pull request, and no ingress
  rule protects the Private Service Connect endpoint of the database, so each job has the
  network tag `clanker-<env>-core-runner`. Egress rules for that tag allow the address of the
  load balancer and the ranges of Private Google Access, where only the Google APIs answer,
  at priority 10, and deny the rest at 11, before every other rule of the home (1000). Only a
  rule of the network below 10, or a hierarchical firewall policy, can open more. On AWS the
  security group of the database admits only the core. Slice 8 adds an allow rule for the
  private endpoint of the GKE control plane.
- The setting `CLANKER_GCP_RUNNER` gives the core the jobs and the accounts. The JSON of
  `tests/runner-setting.json` is what `tofu test` expects of the stack and what the core
  reads in `cmd/clanker/gcprunnersetting_test.go`.

The load balancer has no listener on port 80. Google bills a regional internal Application
Load Balancer for at least three proxies on each forwarding rule, so a redirect on port 80
would about double its price.

### Keycloak

Keycloak imports the realm of the input `keycloak_realm`, the content of
`internal/setup/stack/keycloak-realm.json`, with `keycloak-start.sh` as its entry point.
Both are the files of the home stack on AWS, and `internal/setup/stack` tests that the
stacks pin the same digest. The plan fails when the realm reads a variable that the
container does not get, and the entry point stops the container when such a variable is
empty. Keycloak keeps its users in a file of the instance (`--db=dev-file`), so a new
instance imports the realm again and sessions end, as on AWS. The file is on a persistent
disk, so a restart of the VM keeps the users, and the realm is imported again at each start.
It needs no database. A change of the image, the realm or the variables reaches the VM at
its next boot.

Keycloak runs on a VM and not on Cloud Run, because an organization that enforces
`run.managed.requireInvokerIam` refuses a Cloud Run service whose invoker check is off, and
a browser behind the internal load balancer carries no identity token for a service whose
check is on. The VM needs Container-Optimized OS (`compute.trustedImageProjects` must allow
`projects/cos-cloud`), a Shielded VM if `compute.requireShieldedVm` is enforced, and OS Login
(`compute.requireOsLogin`), which the VM sets. Step 2 of the installer reads these.

#### Read the logs of Keycloak

The stack opens no SSH port, so the logs come from two places.

- Cloud Logging. The VM has `google-logging-enabled = "true"`, and its service account has
  `roles/logging.logWriter` on the project (not `roles/monitoring.metricWriter`: Container-Optimized OS
  does not need it). The output of the container is in the log of the VM:
  `gcloud logging read 'resource.type="gce_instance" AND resource.labels.instance_id="<ID>"'
  --project <project> --freshness 1h`. The ID is `gcloud compute instances describe
  clanker-<env>-core-idp --zone <zone> --format 'value(id)'`.
- The serial console, `gcloud compute instances get-serial-port-output clanker-<env>-core-idp
  --zone <zone>`. After `docker run`, `keycloak-vm.sh` watches the container for 3 minutes. It
  prints the lines `keycloak-vm: Keycloak is ready after N seconds.`, or, when the container
  exits or restarts, `keycloak-vm: the container is not stable: ...` with the exit code and
  the last 60 lines of its log, in lines that start with `keycloak-vm:`. The values of the
  three secrets are replaced by `***`. The container restarts at most 10 times after a failure
  (`--restart=on-failure:10`).

`keycloak-vm.sh` reads the attributes `keycloak-environment` and `keycloak-secrets` line by
line. OpenTofu ends their last line without a newline, and the script adds it, so the last
variable of each attribute (the approver email, the approver password) reaches the container.

The new metadata and the new script reach the VM when it boots: reset it after an apply that
changes them.

### The settings of the core

| Secret `clanker-<env>-<NAME>` | Value |
|---|---|
| `CLANKER_LLM_PROVIDER` | `vertex`: the agent roles call Gemini on Vertex AI with the token of the service account of the core |
| `CLANKER_LLM_PROJECT` | `project_id`, the project that Vertex AI bills |
| `CLANKER_LLM_REGION` | `global`: the global endpoint of Vertex AI. A regional endpoint costs 10% more |
| `CLANKER_LLM_MODEL_<ROLE>` | The model of a role of `vertex_models`, only for a role that it names. A role without one uses the default of the core: `gemini-3.5-flash-lite` for triage, `gemini-3.1-pro-preview` for the others |
| `CLANKER_DATABASE_URL` | `postgres://clanker:<password>@<address of the endpoint>:5432/clanker?sslmode=require&options=-c%20statement_timeout%3D5min` |
| `CLANKER_SIGNING_KEY` | An Ed25519 private key of the broker in base64, as on AWS |
| `CLANKER_PUBLIC_URL` | `https://src-<env>.<dns_domain>` |
| `CLANKER_OIDC_ISSUER` | `https://src-<env>-idp.<dns_domain>/realms/<realm>` |
| `CLANKER_OIDC_CLIENT_ID` | The first client of the realm |
| `CLANKER_OIDC_CLIENT_SECRET` | Random, also in `clanker-<env>-core-idp-CLANKER_OIDC_CLIENT_SECRET` for Keycloak |
| `CLANKER_ADMIN_EMAIL` | `admin@src-<env>-idp.<dns_domain>` |
| `CLANKER_APPROVER_EMAILS` | `approver@src-<env>-idp.<dns_domain>` |
| `CLANKER_RELAY_ADDR` | `0.0.0.0:8443`: the relay port of the core, which the tunnel of the desktop app reaches |
| `CLANKER_RELAY_TARGET` | `<address of the load balancer>:443`: the one destination of the relay |
| `CLANKER_T3_APPROVERS` | `t3_approvers`, only when it is set |
| `CLANKER_GCP_RUNNER` | Phase 2: the project, the region, the container `runner`, and the job, the email and the unique ID of the account of each runner, as JSON (`tests/runner-setting.json`) |
| `CLANKER_SLACK_BOT_TOKEN`, `CLANKER_SLACK_APP_TOKEN`, `CLANKER_SLACK_CHANNEL` | The settings of the Slack app, which the core writes itself (`internal/ownsettings`, `ops/chat/README.md`). The stack makes the secrets with no version, and the core starts without a setting while its secret has no enabled version. The core adds a version for a new value, and clears a setting by destroying each version |
| `CLANKER_GCP_BOOTSTRAP` | The stack makes the secret with no version. Step 10 of the installer, and `clanker bootstrap --cloud gcp`, add the outputs of `00-bootstrap` as its version, so the person needs only `secretmanager.versions.add` on it. Until then the core leaves the setting out and has no runner. `clanker destroy --cloud gcp` destroys its versions, and the destroy of the stack deletes it |

The core lists the secrets with the filter `name:clanker-<env>-` and reads each one whose
rest is a setting name (`internal/gcpsecrets`). The rest of a secret of Keycloak starts with
`core-idp-`, and the database secret of `00-bootstrap` is `clanker-<env>-postgres-admin`, so
the core reads neither.

## Inputs

`clanker install --cloud gcp` writes the values of one project to
`~/.clanker/gcp/<env>/home.tfvars` (mode 0600) and gives the realm in
`TF_VAR_keycloak_realm`.

| Input | Meaning |
|---|---|
| `env_name` | The name of the environment: 3 to 13 characters, no part `core` or two digits, as in `00-bootstrap` |
| `project_id`, `region` | The project and the region |
| `network`, `subnet` | The VPC network of the person (`projects/<p>/global/networks/<n>`) and a subnet of it in the region (`projects/<p>/regions/<r>/subnetworks/<n>`) with Private Google Access. The plan stops when the subnet is not of the network or has no Private Google Access |
| `proxy_subnet_range` | The range of the proxy-only subnet of the region, /26 or larger (Google recommends /23) |
| `proxy_subnet_exists` | Default `false`. `true`: the network has an active proxy-only subnet in the region, whose range is `proxy_subnet_range`, and the stack makes none. A network has one in each region |
| `nat_exists` | Default `false`. `true`: a Cloud NAT gateway covers the subnet, and the stack makes no router and no NAT. A subnet can be in one NAT gateway only |
| `dns_domain` | The domain of the zone, such as `gcp.example.com`: a subdomain that the parent zone delegates to the four name servers of the output `name_servers` |
| `keycloak_realm` | The realm, as JSON text |
| `database_tier` | `db-g1-small` (default) or `db-custom-1-3840` |
| `database_backup_days` | 7 to 35, default 7 |
| `database_deletion_protection`, `database_final_backup` | Default `true`. The removal sets the first to `false`, and the second to `false` when the person wants no final backup |
| `t3_approvers` | 1 or 2, or `null` for no setting |
| `core_image` | The image of the core, `projects/<project>/global/images/<name>`, or `null` (default) for phase 1 |
| `runner_image_digest` | The digest of the runner index in `<image_registry>/runner`, `sha256:<hex>`, or `null` (default) for no runner |
| `core_update_type` | `PROACTIVE` (default) or `OPPORTUNISTIC`: how the group of the core takes a new template |
| `vertex_models` | The Gemini model of some roles of the core (`triage`, `explainer`, `author`, `investigator`, `reviewer`), by the ID without `google/`, such as `{"triage": "gemini-3.8-flash"}`. Default `{}`: each role uses the default of the core. `clanker install --cloud gcp --vertex-model ROLE=ID` sets it |

## Order

`clanker install --cloud gcp` does all of this, with the working copy in
`~/.clanker/gcp/<env>/stack`, the state in `home.tfstate` next to it and the inputs in
`home.tfvars.json` (`docs/HANDOFF.md`, "The home stack on Google Cloud"). By hand:

1. Apply. OpenTofu waits until Cloud SQL, the Private Service Connect endpoint and Keycloak
   are ready. The load balancer sends requests to Keycloak when its health check gets the
   discovery document, a few minutes after the VM boots.
2. Add the four NS records of `name_servers` for `dns_domain` in its parent zone, for
   example a record set of the type NS in Route 53.
3. Google issues the certificate once the CNAME records of its authorizations answer in
   public DNS, often within minutes and sometimes within an hour.
4. Ask for `https://src-<env>-idp.<dns_domain>/realms/<realm>/.well-known/openid-configuration`
   from a machine with a path into the network.

## Teardown

`clanker uninstall --cloud gcp` runs these steps. Before them it stops the core (the group
to size 0), cancels the executions of the runner jobs that run, and destroys the layers of
the environment as `clanker destroy --cloud gcp` does, which also destroys the versions of
`CLANKER_GCP_BOOTSTRAP`. It refuses before any change while `20-cluster` or a layer above
it has resources.

1. Apply with `database_deletion_protection = false` (and `database_final_backup = false`
   for no final backup), only for `google_sql_database_instance.core`.
2. Delete the on-demand backups whose description starts with `clanker upgrade: `, which the
   installer took before the upgrades. Cloud SQL keeps on-demand backups after the deletion
   of the instance until someone deletes them.
3. `tofu destroy`. Cloud SQL takes the final backup when it deletes the instance and keeps
   it for 30 days.
4. Delete the images of the core: the images with the label `clanker_env = <env>` whose name
   starts with `clanker-<env>-core-`. The installer made them outside the state. The runner
   images went with the repository; if it is still there, delete its package `runner`.
5. Delete the NS records of `dns_domain` in the parent zone. A delegation to a zone that no
   longer exists lets someone else serve the names.

## Cost for one month

List prices of us-central1 from memory, not read from the pricing pages, without discounts,
free tiers or taxes. Check them with the pricing calculator before a decision.

| Item | Size | USD each month |
|---|---|---|
| Forwarding rule of the load balancer | 1 | 18 |
| Proxies of the load balancer | at least 3 for each forwarding rule (Google documents the minimum), about 0.025 USD an hour each | 55 |
| Cloud SQL | `db-g1-small`, 10 GB SSD, 7 backups | 28 |
| Private Service Connect endpoint | 1 | 7 |
| Keycloak | `e2-small` | about 12 |
| Disks of Keycloak | two of 10 GB, balanced | about 2 |
| Cloud NAT, the zone, the secrets, the registry, the certificate | small | about 2 |
| The core (phase 2) | `e2-small` | about 12 |
| Disk of the core | 10 GB, balanced | about 1 |
| Images of the core, the bucket, the backups before upgrades | two images of about 40 MB, three on-demand backups of a small database | less than 1 |
| The runners (phase 2) | 6 Cloud Run jobs, billed for 1 vCPU and 2 GiB only while a task runs, and the runner index of each release in the registry | about 1 |
| **Total** | | **about 139** |

`db-custom-1-3840` adds about 25 USD a month.

## What is validated and what is not

Validated, with no Google Cloud credentials:

- `tofu fmt -check`, `tofu init -backend=false`, `tofu validate`.
- `tofu test` with mock providers (`tests/home.tftest.hcl`): no external address; the
  Private Service Connect endpoint and TLS of the database; its protection, backups, final
  backup and flags; the inputs of the removal; the firewall rules; the proxy-only subnet
  and the NAT, made or not; the certificate, its authorizations and the records; the URL map;
  the VM of Keycloak (no external address, Shielded VM, OS Login, Cloud Logging and its log writer role, labels, its disk), its group,
  health check and firewall rule, the image, the variables and the secrets of Keycloak; each secret and its one accessor; the
  values of the settings; the settings of Gemini on Vertex AI, the API, the custom role with
  its one permission and its binding to the core, a model of a role as a setting; the plan
  failures for a model of a role that does not exist and a model with the prefix `google/`;
  the plan failures for a wrong tier, too few backups, a small proxy
  range, a third approver, a long environment name, a subnet of another network, a subnet
  without Private Google Access and a missing realm variable. Phase 2: no core in phase 1;
  the bucket of the images; the template (machine type, disk, virtio-net, no external
  address, account and scope, metadata, labels, no Shielded VM); the group (zone, size,
  autohealing on `/livez`, no surge, the update type of phase 1, labels, the wait); the
  backend of the backend service; the plan failures for an image that is not of a project
  and an unknown update type. Each of 17 rules of phase 2 was broken once, and a run failed
  each time. The runners: none in phase 1; a job and an account for each identity; one task,
  no retry, gen2, the timeout, the image by its digest, the container and its limits, no
  command; the egress, the network tag, and the three egress rules of the tag and their
  priorities; the two roles
  of the core on each job and nothing more; no role of a
  runner account; the setting against `tests/runner-setting.json`; the names for an
  environment of 13 characters; the plan failure for an image by its tag.
- `tofu test`, the settings that the core writes itself: the three secrets in the region with
  no version; the custom role with its three permissions; one binding to read and one to
  write on each of the three secrets, for the core; and no other binding of the role. The
  role Secret Version Manager in place of the custom role fails the run.
- `internal/setup/stack`: the default labels of the provider, the same Keycloak as on AWS,
  that no part of the stack but the jobs and the setting names a runner account, and that
  the names of the settings that the core writes are those of `internal/ownsettings`.

Not done: no plan or apply of phase 2 against Google Cloud, and no runner job ran. Not known yet: that the image
of the release boots from a regional instance template with `VIRTIO_NET`; that a zonal
group takes a regional health check for its autohealing as the documentation says; that an
unmanaged and a managed instance group take the balancing mode `UTILIZATION` in a regional
internal backend service; that
Container-Optimized OS runs `keycloak-vm.sh` with `docker-credential-gcr` for the remote
repository; that Keycloak starts on 2 GB with a heap of half of it; that the management
port of Keycloak is not needed; that Cloud SQL accepts the flags on `db-g1-small` with
PostgreSQL 18; that the endpoint is accepted at once; the organization policies on Private
Service Connect, Cloud NAT and remote repositories; that the egress rules of the runners let
a runner reach the core and nothing else of the network; a network that resolves
`googleapis.com` to an endpoint of Private Service Connect for the Google APIs at an address of
the network, which the deny rule of the runners blocks; the prices.
