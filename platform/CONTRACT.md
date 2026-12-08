# Platform contract

This file is the interface between the cloud-specific OpenTofu code and everything above it.
Four targets implement it: `aws`, `gcp`, `azure` and `local`. The control plane, the policy
rules and the conformance suite read only the names in this file.

## 1. Directory layout

```
platform/
  CONTRACT.md
  modules/
    <cloud>/<capability>/     cloud-specific building blocks (aws, gcp, azure, local)
    shared/platform/          cloud-agnostic layer 40, Kubernetes and Helm providers only
    shared/app/               cloud-agnostic layer 50, Helm and random providers only
    shared/drift/             the rules of drift of an environment, no provider
  stacks/
    <cloud>/<layer>/          one root module per cloud and layer
  drift/
    <env>.json                the rules of drift of one environment; written by pull
                              requests of the control plane, not part of a release
```

Layers are `00-bootstrap`, `10-network`, `20-cluster`, `30-data`, `40-platform`, `50-app`.
Each root module has one OpenTofu state. A root module contains:

| File | Content |
|---|---|
| `versions.tf` | `required_version`, `required_providers` with exact versions, the backend block |
| `variables.tf` | The inputs in section 3 |
| `main.tf` | Provider configuration and module calls |
| `outputs.tf` | The outputs in section 3 |
| `app-<name>.tf` | Layer `50-app` only. One file for each pack of the environment: the variables, the module `app_<name>` and the outputs that come from the manifest of the pack. The control plane writes it; see `50-app` in section 3 |
| `moved.tf` | Layer `40-platform` only. The moves of the objects of the layout of one pack into the module of the first pack. The control plane writes it; see `40-platform` in section 3 |
| `terraform.tfvars` | The values for this environment. The agent edits this file. On a cloud target it does not set the inputs that the job gives (see "State backends") |

## 2. Rules for every root module

1. Use OpenTofu `>= 1.10`. Pin each provider to an exact version.
2. Declare the common inputs `env_name` (string) and `state_location` (string).
3. Read the outputs of lower layers with the `terraform_remote_state` data source only.
   Do not read a lower layer in any other way.
4. Give each output the exact name and type in section 3. Extra outputs are permitted.
   Mark secret values `sensitive = true`.
5. Put a `clanker_env`, `clanker_layer` and `clanker_ttl` label or tag on each cloud resource
   that accepts labels.
6. Layers `40-platform` and `50-app` call `modules/shared/platform` and `modules/shared/app`.
   The root module configures the providers of the shared module for its cloud (`kubernetes`
   and `helm` for `40-platform`, `helm` for `50-app`) and passes nothing cloud-specific
   into the shared module except the inputs in section 3.
7. Use the smallest instance sizes that pass the conformance suite.
8. Layers `30-data` and `40-platform` read the rules of drift of the environment with
   `modules/shared/drift` from `drift/<env>.json` (`docs/PLAN.md` section 5.8). Their
   Kubernetes provider sets `ignore_labels` and `ignore_annotations` to the outputs of that
   module, and `40-platform` passes its output `platform` to `modules/shared/platform` as
   `drift`: the labels and annotations that each namespace keeps, and the Secrets that another
   tool supplies. A missing file means no rules; a file that is not JSON stops the plan.

### State backends

| Cloud | Backend | `state_location` meaning | State key |
|---|---|---|---|
| aws | `s3` with `use_lockfile = true` | bucket name | `<env_name>/<layer>.tfstate` |
| gcp | `gcs` | bucket name | prefix `<env_name>/<layer>` |
| azure | `azurerm` | `<storage account>/<container>` | `<env_name>/<layer>.tfstate` |
| local | `local` | absolute directory path | `<state_location>/<layer>.tfstate` |

The backend block in `versions.tf` is empty (`backend "s3" {}`). The runner supplies the
values with `tofu init -backend-config=...`. Layer `00-bootstrap` creates the backend, so its
own state starts local and `clanker bootstrap` migrates it.

- On AWS, `clanker bootstrap --cloud aws` applies `00-bootstrap` in a copy below the data
  directory, with a local backend override and its inputs as `-var`. Then it moves the state
  to `<env_name>/00-bootstrap.tfstate` in the bucket `clanker-<env_name>-state-<account>`
  with `tofu init -migrate-state -force-copy`. `clanker destroy --cloud aws` reads the state
  of every layer first, destroys the layers with resources from `50-app` down, then moves
  the state of `00-bootstrap` back to a local file and destroys it. Around `40-platform` it
  runs two steps in the cluster (#191), and so does `clanker destroy` on the local target:
  before the layer, it deletes each pod that mounts a claim of the layer (label
  `clanker_layer=40-platform`), with its controller, and waits until none does; after the
  layer, it deletes each Service of type `LoadBalancer` and waits until each is gone, and it
  waits until the CSI driver has deleted each volume with the reclaim policy `Delete` whose
  claim is gone. Each wait stops after five minutes with the names of what is left. The
  file system, its mount targets and the cluster go only after these steps, in `30-data`
  and `20-cluster`.
- On a cloud target the job carries the backend settings. The runner passes them to
  `tofu init` and, when the settings have a `bucket`, sets `TF_VAR_state_location` to it.
  A job on a cloud target without backend settings fails before `tofu` runs. On AWS the
  settings must be exactly `bucket`, `key`, `region`, `use_lockfile = "true"` and
  `encrypt = "true"`, so no setting of the local backend reaches an `s3` backend.
- On the local target the job has no backend settings. The runner passes
  `-backend-config=path=<state directory>/<layer>.tfstate` and sets `TF_VAR_state_location`
  to the state directory.
- After an apply the runner reads the outputs with `tofu output -json`, so they come from
  the backend of the job. It leaves out the sensitive outputs.
- A value in `terraform.tfvars` replaces a `TF_VAR_*` value; only `-var` replaces the file.
  So on a cloud target `terraform.tfvars` does not set `env_name`, `state_location` or
  `broker_principal`, and does not set the inputs that name the region or the account
  (`region`, `location`, `project_id`, `subscription_id`, `broker_issuer`). The job must
  give them.
- On AWS the control plane makes the jobs of layers `10-network` to `50-app`. Their backend
  settings are the output `state_backend` of `00-bootstrap` with
  `key = <env_name>/<layer>.tfstate`. They get `TF_VAR_env_name`, `TF_VAR_state_location`
  (the bucket of `state_backend`) and `TF_VAR_region` (its region). The control plane reads
  `state_backend` from the setting `CLANKER_AWS_BOOTSTRAP`. On a cloud the first deployment
  starts at `10-network`, and the control plane refuses a change to `00-bootstrap`.
- On gcp the output `state_backend` of `00-bootstrap` is `{ bucket }`. The backend
  settings of a layer are that bucket with `prefix = <env_name>/<layer>`, so the state of
  the layer is `<env_name>/<layer>/default.tfstate` and its lock
  `<env_name>/<layer>/default.tflock`. `tofu init` of the `gcs` backend writes an empty
  state where none exists, and the planner may not write a state. So `00-bootstrap` writes
  an empty state for each layer from `10-network` to `50-app` that has none, and never
  writes it again: the applier of the layer owns it. The outputs `project_id` and `region` of
  `00-bootstrap` are the values of the inputs `project_id` and `region` of layers
  `10-network` to `50-app`.
- On AWS and gcp each `applier-<layer>` reads the state of every layer of its environment,
  for `terraform_remote_state`, and writes only the state and the lock of its own layer: on
  AWS `<env_name>/<layer>.tfstate` and `<env_name>/<layer>.tfstate.tflock`, on gcp the
  objects below `<env_name>/<layer>/`. The planner reads the state of the environment and
  writes only its lock files.
- On AWS the inputs that belong to one account (`existing_network_id`,
  `existing_private_subnet_ids`, `image_registry`, `required_tags`,
  `operator_principal_arn`, `cluster_api_cidrs`, `cluster_api_security_group_ids`) are not
  in a file of this repository. `required_tags` are the
  tags that the organization requires: each layer with an AWS provider puts them on what it
  creates. The setting
  `CLANKER_AWS_LAYER_VARIABLES` holds them as a JSON object from the name of a variable to a
  string, a list of strings or a map of strings. The jobs of layers `10-network` to `50-app`
  get each one as `TF_VAR_<name>`. The control plane refuses a name that no layer declares,
  that a `terraform.tfvars` file sets, or that it sets itself.
- On gcp the inputs of `10-network` that belong to one project (`existing_network_id`,
  `existing_subnet_id`, `pods_range_name`, `services_range_name`,
  `private_services_range_name`, `image_registry`) are not in a file of this repository
  either. The job gives them; see `platform/stacks/gcp/README.md`.
- On AWS the `kubernetes` and `helm` providers of `30-data`, `40-platform` and `50-app`
  get the token of the EKS cluster from the exec plugin
  `clanker eks token --cluster <name> --region <region>`. It signs an STS
  `GetCallerIdentity` request with the AWS credentials of the job, as `aws eks get-token`
  does, so no layer needs the AWS command line. The input `eks_token_command` names the
  program. The runner sets `TF_VAR_eks_token_command` to the path of its own program for
  each job on AWS, after the variables of the job: `/usr/local/bin/clanker` in the runner
  image, and the clanker of the installer when it destroys a layer. It is an environment
  variable and not `-var`, because the layers without a Kubernetes provider do not declare
  the input.

### The home of the control plane is not a layer

The setup wizard creates the home of the control plane before any layer exists. That home
is outside this contract. The role that the control plane runs as is the value for
`broker_principal` of `00-bootstrap` on AWS.

## 3. Inputs and outputs for each layer

Types use OpenTofu syntax. "Local" shows how the local target satisfies the row.

### 00-bootstrap

| Input | Type | Meaning |
|---|---|---|
| `env_name` | `string` | Environment name, for example `aws-sandbox` |
| `state_location` | `string` | See the backend table |
| `broker_principal` | `string` | Identity that can assume the agent roles. Empty on local |
| `ttl_hours` | `number` | Lifetime of the environment. `0` means no TTL |

| Output | Type | Meaning | Local |
|---|---|---|---|
| `state_backend` | `map(string)` | Backend configuration for the other layers | `{ path = <dir> }` |
| `evidence_bucket` | `string` | Bucket for audit evidence and backups | Directory path |
| `identities` | `map(string)` | Keys `observer`, `planner`, `debugger`, `applier-10-network` … `applier-50-app`, and on AWS `runbook`. Values are role ARNs, service account emails or managed identity IDs | Kubernetes service account names |
| `permission_guard` | `string` | ID of the permission boundary, deny policy or assignment condition. On gcp it is empty when the person chose to run without the deny policy (`deny_guard = false`, see `platform/stacks/gcp/README.md`) | Empty |

### 10-network

| Input | Type | Meaning |
|---|---|---|
| `network_cidr` | `string` | Address range for the environment |
| `zone_count` | `number` | Number of zones to use |

| Output | Type | Meaning | Local |
|---|---|---|---|
| `network_id` | `string` | VPC, VPC network or VNet ID | Docker network name |
| `private_subnet_ids` | `list(string)` | Subnets for nodes and data services | `[]` |
| `public_subnet_ids` | `list(string)` | Subnets for load balancers | `[]` |
| `image_registry` | `string` | Registry host and path prefix for Paperboat images | `localhost:5001` registry container |

### 20-cluster

| Input | Type | Meaning |
|---|---|---|
| `kubernetes_version` | `string` | Minor version, for example `1.34` |
| `node_image_version` | `string` | Node OS image version. Empty means the cloud default |
| `node_count` | `number` | Number of worker nodes |
| `node_size` | `string` | Instance type or VM size |

| Output | Type | Meaning | Local |
|---|---|---|---|
| `cluster_name` | `string` | Cluster name | kind cluster name |
| `cluster_endpoint` | `string` | API server URL | kind API URL |
| `cluster_ca_certificate` | `string`, sensitive | PEM, not base64 | From kind |
| `kubeconfig_path` | `string` | Path of a kubeconfig file. Empty on the clouds, which use exec authentication | File in the state directory |
| `kubernetes_version` | `string` | Version that runs now | From kind |
| `node_image_version` | `string` | Node image that runs now | kind node image tag |

### 30-data

| Input | Type | Meaning |
|---|---|---|
| `postgres_version` | `string` | Full version, for example `17.5` |
| `postgres_storage_gb` | `number` | Database storage |
| `shared_fs_capacity_gb` | `number` | Shared file system capacity |
| `backup_retention_days` | `number` | Retention for automatic backups |
| `eks_token_command` | `string` | AWS only. The program that the `kubernetes` and `helm` providers run for the token of the EKS cluster (`eks token`), and the steps of a host pack run for `host run`. Default `clanker`. The runner gives its own path (section 2) |
| `required_tags` | `map(string)` | AWS only. The tags that the organization requires, in the `default_tags` of the AWS provider with the `clanker_*` tags. Default `{}`. The control plane gives it from its setting |

| Output | Type | Meaning | Local |
|---|---|---|---|
| `postgres_host` | `string` | Private host name | In-cluster service DNS name |
| `postgres_port` | `number` | Port | `5432` |
| `postgres_sslmode` | `string` | libpq `sslmode` for connections to Postgres: `require` on aws, gcp and azure | `disable`: the local Postgres has no TLS |
| `postgres_admin_secret_ref` | `string` | Secret store reference for the admin credential | `<namespace>/<secret name>` |
| `postgres_version` | `string` | Version that runs now | Image tag |
| `rwx_storage_class` | `string` | Name of a `StorageClass` that supports `ReadWriteMany` | Static volume class |
| `backup_bucket` | `string` | Bucket or path for database backups | Directory on the node |
| `data_namespace` | `string` | Local target only: the namespace of the data services in the cluster | `clanker-data` |

This layer makes the server and its admin user `postgres`, and no database for the
application. `40-platform` makes that database.

### 40-platform

| Input | Type | Meaning |
|---|---|---|
| `packs` | `list(string)` | Names of the application packs of the environment, in the order of their installation, for example `["paperboat"]`. Required, one or more. For each pack the namespace, the database role, the database, the secret `<name>-db` and the claim `<name>-shared` have its name. The control plane writes the line |
| `workloads_namespaces` | `list(string)` | Packs that get the namespace `<name>-workloads` for the pods that the application starts, such as the workspaces of Coder. Default `[]`. The control plane writes the line from `deploy.workloads_namespace` of each pack |
| `hosts` | `map(object)` | AWS only. The host packs of the environment (`docs/PACKS.md` part E), each with its `instance_type` and the size of its data volume `data_gb`. Default `{}`. Each must be in `packs`. The control plane writes the line, on one line, from `deploy.host` of each host pack, and keeps the entry of a pack that stays: a person changes a machine there |
| `public_port` | `number` | Port of the public listener. Default `80` |
| `collector_endpoint` | `string` | Address of the control plane for the data of the collector, for example `http://host:7070/otlp`. Default empty: no collector |
| `collector_token` | `string`, sensitive | Token that the collector sends to the control plane. Default empty |
| `pack_inputs` | `map(map(string))`, sensitive, ephemeral | The inputs of each pack (`deploy.inputs`), by the name of the pack and the key of the input. Default `{}`. The control plane gives it in each job from its settings `CLANKER_PACK_<NAME>_<KEY>`, and the value that it makes for each generated input. It is ephemeral: no plan file and no state holds it |
| `pack_inputs_revision` | `map(number)` | For each pack with inputs, a keyed hash of the values from the control plane, 1 or more. Default `{}`. The layer writes the secret `<name>-inputs` again when it changes. It makes no such secret when the rules of drift say that another tool supplies it (rule 8 of section 2) |
| `eks_token_command` | `string` | AWS only. The program that the `kubernetes` and `helm` providers run for the token of the EKS cluster (`eks token`), and the steps of a host pack run for `host run`. Default `clanker`. The runner gives its own path (section 2) |
| `required_tags` | `map(string)` | AWS only. The tags that the organization requires, in the `default_tags` of the AWS provider with the `clanker_*` tags. Default `{}`. The control plane gives it from its setting |
| `dns_zone_id` | `string` | AWS only. ID of the public Route 53 zone of the installation, in which the layer makes the record `*.<app_domain>`. Default empty: no record and no domain. The home stack gives it in `CLANKER_AWS_LAYER_VARIABLES` |
| `app_domain` | `string` | AWS only. Domain of the host names of the packs, `src-<env>.<zone>`: the host name of the dashboard, whose own record is the installer's. Set with `dns_zone_id`, or neither. The home stack gives it in `CLANKER_AWS_LAYER_VARIABLES`, and the core does not scrub it |

| Output | Type | Meaning | Local |
|---|---|---|---|
| `packs` | `map(object)` | The objects of each pack by its name: `namespace` (the name of the pack, with the label `clanker.dev/application=true`), `workloads_namespace` (`<name>-workloads` or empty), `secret_name` (`<name>-db`, see below) and `shared_volume_claim` (`<name>-shared`, `ReadWriteMany`) | Same |
| `gateway_name` | `string` | Name of the Gateway that the routes of the application attach to | `clanker` |
| `gateway_namespace` | `string` | Namespace of the Gateway | `clanker-gateway` |
| `public_address` | `string` | Host name or IP address that serves the application | `localhost:8088` |
| `public_port` | `number` | Port of the public listener: the input `public_port` | `8088` |
| `app_domain` | `string` | Domain of the host names of the applications. A route with `hostname` gets `<name>.<app_domain>`. Empty: no application has a host name, and the environment holds one pack. AWS: the input `app_domain`, with the record `*.<app_domain>` for the internal load balancer of Envoy; the addresses answer inside the network only, over plain HTTP. Google Cloud and Azure have none yet | `127-0-0-1.sslip.io` |
| `targets` | `map(map(string))` | Where each pack runs, by the name of the pack. The key `application` has the namespace of its components. The key `data` has the namespace of its data services, or it is empty when they are not in the cluster. The key `workloads` has the namespace `<name>-workloads`, or it is empty when the pack is not in `workloads_namespaces`. The control plane reads the namespaces of a debug session and of the rights of its identities from this output, not from the application pack | `data` is the output `data_namespace` of `30-data` |
| `collector_namespace` | `string` | Namespace of the OpenTelemetry Collector that sends the state of the workloads in the namespace of each pack to the control plane. Empty when `collector_endpoint` is empty | `clanker-observe` when the control plane sets `collector_endpoint` |
| `pack_inputs_revision` | `map(number)` | The input `pack_inputs_revision` of this apply: the revision of the inputs of each pack that it wrote into `<name>-inputs`, a keyed hash that tells nothing about a value. At each start the control plane compares it with the revision of its settings and opens the work item `pack-inputs` when they differ (`docs/PACKS.md` D.4) | The same on each target |

The control plane gives `collector_endpoint` and `collector_token` to the runner as
`TF_VAR_collector_endpoint` and `TF_VAR_collector_token`; they are not in `terraform.tfvars`.

The entry point is the same on every target, the local target too:

- The layer installs Envoy Gateway with one release. A second release installs the chart
  `modules/shared/platform/gateway` after it: the EnvoyProxy `clanker`, the GatewayClass
  `envoy` and the Gateway `gateway_name` in `gateway_namespace`. A `kubernetes_manifest`
  for these kinds cannot be planned on a new cluster, because their CRDs come with the
  first release.
- The Gateway has one HTTP listener on `public_port`. It admits routes only from
  namespaces with the label `clanker.dev/application=true`.
- Envoy Gateway makes the Service `clanker-envoy` in `envoy-gateway-system`. On a cloud it
  is a `LoadBalancer` Service. When the root gives no `public_address` (aws), the shared
  module reads the address of the load balancer from this Service once, after the release
  of the Gateway. Nothing waits for the address: the aws root fails the apply when the
  Service has none yet.
- The EnvoyProxy runs two Envoy pods, spread over the zones when it can
  (`topology.kubernetes.io/zone`, `ScheduleAnyway`), with a `PodDisruptionBudget` of
  `minAvailable: 1`. The `LoadBalancer` Service has `externalTrafficPolicy: Local`; the
  `NodePort` Service of the local target has `Cluster`.
- The ClusterRole `clanker-httproute-admin` adds the rights on `httproutes` to the
  ClusterRole `admin`, so the applier of `50-app` can manage the route in its namespace.
- The namespace `<name>-workloads` has no label `clanker.dev/application`, so the Gateway
  admits no route from it, and the collector does not read it. A pod there can have any
  spec, so it is not in the namespace of the pack, where it could mount the secret
  `<name>-db`. Only
  the applier of `50-app` has rights there: the role `admin` on the local target, for the
  Role that the chart of the application makes there. The runbook and debugger identities
  have none, and no runbook or debug session gets this namespace.
- On the local target the public DNS answers every name under `app_domain` with
  `127.0.0.1`. That is the host port of the gateway for the browser and the control plane,
  but not for a pod. So the layer writes the key `Corefile` of the ConfigMap
  `kube-system/coredns` (the module input `rewrite_cluster_dns`): the Corefile of kubeadm
  with one rewrite, which answers each name under `app_domain`, and no other name, with the
  Service of Envoy, under the name of the question. The Service has the port `public_port`
  too, so one URL works from the host and from a pod. CoreDNS reloads the file about a
  minute after the apply. The destroy of the layer takes the key out; the destroy of
  `20-cluster` then deletes the cluster.
- On AWS, with `dns_zone_id` and `app_domain`, the layer makes one alias A record
  `*.<app_domain>` in that zone for the internal load balancer of Envoy (`dns.tf`). It
  answers every name below `app_domain`, at any depth, with the private addresses of the
  load balancer, for a pod and for a person in the network; the cluster DNS needs no rewrite.
  The record of `app_domain` itself is the dashboard, which the home stack makes. The
  destroy of the layer, or an apply without `dns_zone_id`, deletes the record.
  `applier-40-platform` may change this record and no other: `00-bootstrap` gets the same
  two inputs from the installer and names the record in the boundary of the agent roles and
  in the policy of `applier-40-platform`.

The objects of each pack are in the module `modules/shared/platform/pack`, one instance
for each name of `packs` (`module.platform.module.pack["<name>"]`), so the plan of an
addition or a removal changes the objects of that pack and the list of namespaces of the
collector. `moved.tf` moves the objects of a layer from before several packs, which were in
`module.platform` itself, into the instance of the first pack; a move of an object that is
not in the state does nothing (`docs/PACKS.md` C.9).

An application can start pods of its own that mount the claim `<name>-shared`, such as the
servers of the JupyterHub users or the content jobs of Posit Connect. They are in no Helm
release, so the destroy of `50-app` leaves them, and while one runs the claim stays
`Terminating` (finalizer `kubernetes.io/pvc-protection`). So each instance has the module
`claim` when the root gives `claim_release` (local and aws): a `terraform_data` that names
the claim, so OpenTofu destroys it first. Its destroy-time `local-exec` runs `clanker claim
release`, which deletes each pod that mounts the claim with its Job, Deployment or other
controller and waits until none does, or fails after five minutes with each pod that is
left. The runner and the installer give their own program in `CLANKER_PROGRAM`. With `{}`
the step reads the kubeconfig in `KUBE_CONFIG_PATH`; with `eks` it gets the token of the
cluster from the AWS keys of the job, as `clanker eks token` does. This covers the removal
of one pack through the core. A layer applied before this step has no such resource in its
state; the destroy of the environment runs the same release before `40-platform` (section
2).

The database of each pack is the same on every target:

- Only the cluster reaches Postgres on every target, so a Kubernetes Job in the namespace
  `clanker-platform` makes the role and the database with `psql`, as the admin user. The
  admin credential is in a secret in that namespace, never in the namespace of the pack.
- The role `<name>` can log in and is not a superuser. It owns the database `<name>`, and
  `PUBLIC` cannot connect to that database. The password is a `random_password` in the
  state of the layer.
- The SQL can run again. It stops when `<name>` is the admin user, a superuser, or the name
  of a database of another role. It grants the role to the admin user before
  `CREATE DATABASE ... OWNER`: from PostgreSQL 16, an admin user that is not a superuser
  (RDS, Cloud SQL, Azure) must be able to `SET ROLE` to the owner.
- The name of the Job ends with a hash of the SQL, the client image, the host, the port, the
  `sslmode`, the name and the password of the role. A change of one of them replaces the Job,
  so it runs again. A rotation of the admin password does not run it again.
- The secret `<name>-db` has `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSWORD`,
  `PGSSLMODE` and `DATABASE_URL` =
  `postgresql://<name>:<password>@<host>:<port>/<name>?sslmode=<postgres_sslmode>`. The
  layer writes it after the Job.
- When `pack_inputs_revision` has an entry for the pack, the layer writes the secret
  `<name>-inputs` in the namespace of the pack with one key for each input in
  `pack_inputs`. It writes the values through the write-only argument `data_wo` of
  `kubernetes_secret_v1`, so the plan and the state have the revision and not the values. A
  revision without inputs stops the plan.
- The Helm release `<name>-database` in `clanker-platform` holds no object. Its chart
  (`modules/shared/platform/pack/drop`) has one pre-delete hook: a Job that runs
  `drop.sql` with `psql` as the admin user, with `DROP DATABASE <name> WITH (FORCE)` and
  `DROP ROLE <name>`. The removal of a pack uninstalls the release first, Helm waits for
  the hook, and a hook that fails stops the destroy. The SQL never drops the admin user, a
  superuser or a database that another role owns.

### 50-app

The layer is the same for every pack. The pack brings data, not OpenTofu: its chart, its
values files and a release record for each release (`docs/PACKS.md` B.10). Its deploy files
are in `apps/<name>/` of the platform repository.

The layer has one state for every pack of the environment, with one module for each pack
(`docs/PACKS.md` C.2). The static files of the root (`main.tf`, `variables.tf`,
`versions.tf`) have only the inputs of the environment; `main.tf` gives the local values
`app_platform` (the inputs of the platform for every pack) and `admin_token`. The control
plane writes `app-<name>.tf` of each pack from its manifest (`internal/applayer`), because
OpenTofu needs declared names: the variables of the pack, `module "app_<name>"` with the
names of the objects that `40-platform` makes for the pack (`<name>`, `<name>-workloads`,
`<name>-db`, `<name>-shared`), and the two outputs. The names are in the file, not read
from the output `packs`, so the plan of an addition is made before `40-platform` applies
the new pack. The file of the first
pack also has `moved { from = module.app, to = module.app_<name> }`, for a layer from
before several packs. The control plane also writes the lines of each pack in
`terraform.tfvars`, and the lines `packs` and `workloads_namespaces` and `moved.tf` of
`40-platform`. A new control plane writes them when it seeds the platform repository. The
files of the example pack are committed, and a Go test fails when they are not what the
control plane writes.

The variables and the outputs of the packs of one environment are in one root module, so
two packs cannot have the same variable or the same output name (`docs/PACKS.md` C.1).

A host pack (`deploy.kind` `host`, `docs/PACKS.md` part E) runs on a machine that
`40-platform` makes on AWS. Its `app-<name>.tf` is in the stack of AWS only, and the
control plane refuses the pack on another target. The file calls
`modules/aws/host-app` with the host fields of the manifest. That module writes the Run
Command document `clanker-<env>-deploy-<name>` and runs its step `install` on the host with
`clanker host run` from a `local-exec` provisioner, and after it the step `licence` when
`host_inputs_revision` has a revision for the pack. The file has no ID of the host: the plan
of an addition is made before `40-platform` makes the machine, and `clanker host run` finds
it by its name when it runs. The deploy files of a host pack also have `host/` of the
pack. Its URL output is empty until the route of a host pack is built.

| Input | Type | Meaning |
|---|---|---|
| `<version_variable>` | `string` | Release to run, for example `1.1.0`. It must match `^[0-9]+.[0-9]+.[0-9]+(-[a-z][a-z0-9]*)?$`. Paperboat: `paperboat_version` |
| A variable for each entry of `deploy.settings` | `number` or `bool` | A number has a validation for its bounds. Paperboat: `api_replicas`, `worker_replicas`, `web_replicas` (1 to 5) and `loadgen_enabled` |
| `admin_token` | `string`, sensitive | Local only. The token for fault injection in demo mode. Default empty |
| `eks_token_command` | `string` | AWS only. The program that the `kubernetes` and `helm` providers run for the token of the EKS cluster (`eks token`), and the steps of a host pack run for `host run`. Default `clanker`. The runner gives its own path (section 2) |
| `required_tags` | `map(string)` | AWS only. The tags that the organization requires, in the `default_tags` of the AWS provider with the `clanker_*` tags. Default `{}`. The control plane gives it from its setting |
| `host_inputs_revision` | `map(number)` | AWS only. The revision of the inputs of each host pack that the control plane wrote into the parameters of its host below `/clanker-host/<env>/<name>/inputs/`, a keyed hash that tells nothing about a value. Default `{}`. A new revision runs the step `licence` of the pack (`docs/PACKS.md` E.12). The values never reach OpenTofu |

| Output | Type | Meaning |
|---|---|---|
| `<url_output>` of each pack | `string` | URL that serves the application. Paperboat: `app_url` |
| `<version_variable>` of each pack | `string` | Release that runs now |
| `host_inputs_revision` | `map(number)` | AWS only. The input `host_inputs_revision` of this apply: the revision of the inputs of each host pack that its step `licence` brought to its host. The control plane compares it with the revision that it wrote, and opens the work item `pack-inputs` when they differ |

`modules/shared/app` installs three Helm releases in the namespace of the pack, in this
order:

1. `<name>-platform`, the chart `modules/shared/app/platform` of the core: the HTTPRoute
   `<name>`, the ConfigMap `<name>-platform` and the Secret `<name>-generated`. It comes
   first, so a chart can read the ConfigMap and the Secret when its pods start.
2. `<name>`, the main chart. The release record of the version selects it: an archive of
   the pack in `apps/<name>/charts/`, whose SHA-256 the layer checks with `filesha256`
   against `chart_sha256`; or a chart in a repository, which the runner fetches at apply;
   or, with no chart in the record, `apps/<name>/chart`. An `oci://` chart is
   `<repository>/<chart_name>@<chart_digest>` with `version = chart_version`, so Helm
   checks that the digest is the digest of that version. Helm does not check the digest
   of a chart in an `https://` repository. When the pack has records and the version has
   none, a precondition stops the plan and names the record to add. The runner fetches
   such a chart without a credential: each job gets a registry configuration of its own
   (`HELM_CONFIG_HOME`, `HELM_REGISTRY_CONFIG` and `DOCKER_CONFIG`), so Helm asks no
   credential helper of the machine.
3. `<name>-extras`, the chart `apps/<name>/extras`, when the pack has `deploy.extras`.

Each release has `timeout = deploy.timeout_seconds` (default 300) and `wait = true`. The
first two have `atomic = false`: Helm never rolls back by itself, because a release can
have migrated the database. The extras release has `atomic = true`: a failed install, for
example of a hook that fails, leaves no release behind, so the next apply installs it
again. Helm refuses to install a name that a failed release still has.

## 4. Chart interface

The main chart gets its values in this order, the last one wins:

1. The defaults of the chart.
2. `apps/<name>/values/values.yaml`, then `values-<cloud>.yaml`, when the pack has them.
3. The `values` of the release record.
4. The values of the platform, below, when the chart is the chart directory of the pack.
5. The settings, with Helm `set`, as `--set <path>=<value>` would set them.

The values of the platform. The extras chart gets them too. A chart that a release record
names, as an archive or in a repository, is a chart of another project and does not get
them: its values schema can refuse a key that it does not know, as the schema of Zero to
JupyterHub does.

| Value | From |
|---|---|
| `platform.name` | The name of the pack |
| `platform.namespace` | The namespace of the pack, `40-platform.packs[<name>].namespace` |
| `platform.version` | The version variable |
| `platform.url` | The URL output: `http://<name>.<app_domain>:<public_port>` for a route with a host name when the target has an `app_domain`, else `http://<public_address>` |
| `platform.hostname` | `<name>.<app_domain>` for a route with a host name when the target has an `app_domain`, else empty. A route has a host name when the pack asks for one with `deploy.route.hostname`, or when it is not the first pack of the environment without one (`docs/PACKS.md` C.3) |
| `platform.imageRegistry` | `10-network.image_registry` |
| `platform.databaseSecret` | `40-platform.packs[<name>].secret_name`: the Secret `<name>-db` |
| `platform.sharedVolumeClaim` | `40-platform.packs[<name>].shared_volume_claim`: the claim `<name>-shared` |
| `platform.generatedSecret` | `<name>-generated`, or empty when the pack has no `deploy.secrets` |
| `platform.adminToken` | `admin_token`, with `set_sensitive`. Empty off demo mode |

A chart of another project cannot read `platform.*`. The values files of the pack connect
it to these objects in the namespace of the pack, by name, with `env` and `envFrom`:

| Object | Content |
|---|---|
| Secret `<name>-db` | `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSWORD`, `PGSSLMODE`, `DATABASE_URL` (see `40-platform`) |
| ConfigMap `<name>-platform` | `APP_URL` (`platform.url`), `APP_HOSTNAME` (`platform.hostname`), `APP_WILDCARD_HOST` (`*.<name>.<app_domain>` for a route with `wildcard`, else empty), `APP_VERSION`. The host names have no port |
| Secret `<name>-generated` | One key for each entry of `deploy.secrets`, each with a random value of 32 letters and digits that the state of the layer keeps |
| Secret `<name>-inputs` | One key for each input of `deploy.inputs` that a person gave, and for each generated input, from `40-platform`. Only a pack with inputs has it. A chart reads a key that can be absent with `optional: true` |
| PersistentVolumeClaim `<name>-shared` | `ReadWriteMany` |

A pack can have a data pod: the pod `<name>-data-0` of a StatefulSet `<name>-data` of its
extras chart, which mounts the claim `<name>-shared` and runs no program of its own. The
runbook identity may exec into that pod (`pods/exec`, `create` and `get`, for that name
only) and into no other pod of the namespace, so a runbook can read and write the claim
also while the application is stopped. The Posit Connect pack has one
(`packs/connect/PACK.md`, "Backup and restore").

The chart makes no Gateway, no route and no Service of type `NodePort` or `LoadBalancer`.
The HTTPRoute `<name>` of the core attaches the `ClusterIP` Service `deploy.route.service`
on `deploy.route.port` to the Gateway of `40-platform`, with the path prefixes of
`deploy.route.paths` (every path when it has none) and the request timeout
`deploy.route.timeout_seconds` (`0` is no timeout; with none, the default of the gateway).
With `deploy.route.hostname` and an `app_domain`, the route has the host name
`<name>.<app_domain>`, and with `deploy.route.wildcard` also `*.<name>.<app_domain>`;
it then gets only requests for those names. Without them it gets every host name.

Paperboat reads `platform.imageRegistry` and `platform.version` for its image,
`platform.databaseSecret`, `platform.sharedVolumeClaim` and `platform.adminToken`. Its
Service `paperboat-web` (port `8080`) is the route service.

## 5. Local target specifics

- The runner sets `KIND_EXPERIMENTAL_DOCKER_NETWORK` to the `network_id` output of `10-network`.
- Host port `8088` maps to node port `30080`. The Envoy Service is a `NodePort` Service
  with node port `30080` for the listener port `8088`. Host port `5001` is the image
  registry.
- `app_domain` is `127-0-0-1.sslip.io`: the public DNS of sslip.io answers every name
  under it with `127.0.0.1`, and CoreDNS answers them in the cluster with the Envoy Service
  (see `40-platform`). A router or resolver that drops DNS answers with a private address
  also drops these; then a line in the hosts file of the machine is the fallback.
- The local target has no cloud identities. The broker issues Kubernetes service account
  tokens for the `identities` in `00-bootstrap`.
- The storage class `shared-rwx` has no provisioner. `30-data` makes four `hostPath`
  volumes for it, `clanker-shared` and `clanker-shared-2` to `-4`, so an environment of the
  local target holds four packs, each with its claim `<name>-shared`. A volume keeps its
  files after the removal of its pack and is not bound again.

## 6. Conformance

`conformance/` contains one suite. A target is supported when the suite passes:

1. The cluster API answers.
2. Two pods write and read the same file on the `ReadWriteMany` volume.
3. Postgres accepts a connection from inside the cluster.
4. `public_address` serves the application of the pack, and its primary check passes.
5. A database backup completes and restores into a scratch database.
6. A pod reads the application secret.
