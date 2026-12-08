# Google Cloud target

These six root modules implement `platform/CONTRACT.md` on Google Cloud. Each root has one
OpenTofu state in the `gcs` backend, with the prefix `<env_name>/<layer>`. The building
blocks are in `platform/modules/gcp/`.

Each root takes `project_id` and `region` in addition to the contract inputs.

## What each layer creates

| Layer | Resources |
|---|---|
| `00-bootstrap` | The service APIs. The state bucket, the evidence bucket and the backup bucket of `30-data` (versioned, uniform bucket-level access, no public access; with `ttl_hours` above 0 a destroy removes each of the three buckets with its objects). The state bucket keeps the 20 newest noncurrent versions of each object, and the other two keep every version. An empty state `<env>/<layer>/default.tfstate` in the state bucket for each layer from `10-network` to `50-app` that has no state (see "The empty states of the layers"). The Secret Manager secret `clanker-<env>-postgres-admin` for the database password of `30-data`. Service accounts `clanker-<env>-observer`, `clanker-<env>-planner`, `clanker-<env>-debugger`, `clanker-<env>-apply-<number>` for each layer from 10 to 50, and `clanker-<env>-node`. The IAM bindings, and the IAM deny policy `clanker-<env>-agent-guard` unless `deny_guard` is `false` |
| `10-network` | Only the internal address `clanker-<env>-gateway` in the existing subnet, for the load balancer of the gateway. The layer uses the network, the subnet, its secondary ranges and the private services access range of the person, and makes none of them: no network, subnet, router, NAT gateway, external IP address or Artifact Registry repository. It reads the subnet and the range, and the plan stops when the subnet is not in the network or the region, has no secondary range `pods_range_name` or `services_range_name`, or has no Private Google Access, or when the range is not for private services access of the network |
| `20-cluster` | A GKE Standard cluster with private nodes and a public control plane endpoint, GKE subsetting, Workload Identity and the Filestore CSI driver add-on. One node pool of Arm nodes (C4A or T2A), because every release image is arm64. C4A boots from Hyperdisk Balanced, T2A from Persistent Disk Balanced. The nodes do not get the taint `kubernetes.io/arch=arm64:NoSchedule`, because all nodes are Arm and the charts set no toleration. The cluster is zonal when `zone_count` in `10-network` is `1`, and regional when it is larger |
| `30-data` | A Cloud SQL for PostgreSQL instance `clanker-<env>-30-postgres-<suffix>` (`db-f1-micro`, private IP only, daily backups). Cloud SQL sets the password of the `postgres` user when it creates the instance, and the layer writes it as a new version of the secret of `00-bootstrap`. A Filestore `BASIC_HDD` instance, the `StorageClass` `clanker-rwx` and one `ReadWriteMany` `PersistentVolume`. Its output `backup_bucket` is the backup bucket of `00-bootstrap` |
| `40-platform` | Nothing with the `google` provider. It calls `modules/shared/platform` with the internal address of `10-network` as `public_address` and two annotations on the Envoy Service: `networking.gke.io/load-balancer-type: Internal` and `networking.gke.io/load-balancer-ip-addresses: clanker-<env>-gateway`. The GKE service controller then makes an internal passthrough Network Load Balancer on that address. The shared module installs Envoy Gateway and the Gateway of the platform, and a Job in the cluster makes the database and the role of the application in Cloud SQL |
| `50-app` | Nothing on Google Cloud. It calls `modules/shared/app` |

Layers `30-data` and `40-platform` configure the `kubernetes` provider with the cluster
endpoint and CA certificate from the `20-cluster` state and the access token from
`data.google_client_config`. Layers `40-platform` and `50-app` configure the `helm` provider
in the same way. Layer `20-cluster` makes no Kubernetes object and has no `kubernetes` provider.

### Additions to the contract

| Layer | Addition | Reason |
|---|---|---|
| All | Inputs `project_id`, `region` | Provider configuration |
| All | `env_name` has 3 to 13 characters, and no part between hyphens is `core` or two digits | See "Names" |
| `00-bootstrap` | `broker_principal` must be `serviceAccount:<email>` | Only the service account of the control plane mints tokens. See "How an applier gets access" |
| `00-bootstrap` | Input `deny_guard`, output `deny_guard`. `permission_guard` is empty when `deny_guard` is `false` | See "Guard" |
| `00-bootstrap` | Outputs `clanker_ttl`, `node_service_account`, `backup_bucket`, `postgres_admin_secret` | Layers 10 to 30 read the label value. Layer 20 reads the node account. Layer 30 reads the bucket and the secret |
| `00-bootstrap` | Outputs `project_id`, `region`. `state_backend` is `{ bucket }`, and a layer adds `prefix = <env_name>/<layer>` | The values of the inputs `project_id` and `region` of layers 10 to 50, which `terraform.tfvars` does not set |
| `10-network` | Inputs `existing_network_id`, `existing_subnet_id`, `pods_range_name`, `services_range_name`, `private_services_range_name`, `image_registry`. `network_cidr` is not used | The layer uses the existing network of the person, as AWS does with `existing_network_id`. The installer makes the registry, as on AWS |
| `10-network` | Outputs `zones`, `pods_range_name`, `services_range_name`, `private_services_range_name`, `gateway_address`, `gateway_address_name` | Layers 20, 30 and 40 read them |
| `20-cluster` | Input `deletion_protection`, output `cluster_location` | An environment with a TTL must be destroyable |
| `20-cluster` | `kubernetes_version` must be `1.36` or later | The cluster is made with no default node pool. See "What is validated and what is not" |
| `20-cluster` | `node_image_version` is a full GKE version | On GKE the node version sets the node OS image |
| `20-cluster` | `node_size` is a C4A or T2A machine type | Every release image is arm64 |
| `30-data` | `postgres_version` uses only the major version | Cloud SQL selects the minor version |
| `30-data` | `shared_fs_capacity_gb` must be 1024 or more | Minimum of the Filestore `BASIC_HDD` tier |
| `30-data` | Input `deletion_protection`, output `shared_fs_capacity_gb` | Layer 40 gives the capacity to the shared module |

`public_subnet_ids` is an empty list: the load balancer is internal.

The inputs of `10-network` that name the network, the subnet, the ranges and the registry
belong to one project. They are not in a file of this repository: the job gives them, and
the installer finds them.

### Labels

The `google` provider puts `clanker_env`, `clanker_layer` and `clanker_ttl` on each resource
through `default_labels`. The node VMs and the Cloud SQL instance do not get provider default
labels, so their modules set the labels directly. The GKE service controller makes the
forwarding rule of the internal load balancer of the gateway, and it gets no `clanker_*`
labels. A label value cannot hold a timestamp, so
`clanker_ttl` is the lifetime: `72h` for `ttl_hours = 72`, and `none` for `0`.

## Agent identities

| Identity | Access |
|---|---|
| `observer` | Standing viewer roles for Compute Engine, GKE, Cloud SQL, Filestore, Artifact Registry, Logging and Monitoring. No role that reads a secret value or the state |
| `planner` | The `observer` roles and `roles/iam.securityReviewer` on the project. On the state bucket it reads the objects below `<env>/` and writes only the lock files `<env>/*.tflock`. It reads the database secret of this environment |
| `applier-<layer>` | Admin roles for the services of its layer. On the state bucket it reads the objects below `<env>/` (the states that `terraform_remote_state` reads) and writes only those below `<env>/<layer>/`: its state `default.tfstate` and its lock `default.tflock`. `applier-30-data` adds versions to the database secret and changes only the Cloud SQL instances `clanker-<env>-30-*`. `applier-40-platform` reads the database secret |
| `debugger` | `roles/container.clusterViewer`. Kubernetes RBAC must give the namespace access. These layers do not create that RBAC |

The role lists are in `platform/modules/gcp/agent-identities/main.tf`.

### Names

The service accounts are `clanker-<env>-<role>`: `observer`, `planner`, `debugger`,
`apply-10` to `apply-50` and `node`. Google Cloud allows 30 characters in a service account
ID, so `env_name` has 13 characters at most. Two environments can share a project.

### Scope

The home of the control plane can share the project. Its names start with
`clanker-<env>-core`. No agent identity can read or change a secret, a bucket, a key or a
database of that home:

- No agent identity has a Secret Manager, Cloud Storage or Cloud KMS role on the project.
  Secret Manager checks the create of a secret on the project, so a condition on the name
  cannot allow it, and no Google Cloud document says that one can allow the create of a
  bucket. So `00-bootstrap` makes the backup bucket and the database secret of `30-data`,
  and gives the roles on that secret and on the state bucket only.
- The state bindings have IAM conditions on the object names. The reads match the bucket and
  the objects below `<env>/`. The writes of `applier-<layer>` match only the objects below
  `<env>/<layer>/`, and those of the planner only the `.tflock` objects below `<env>/`. Each
  condition of a role has its own title: `clanker-state-of-<env>` for the reads,
  `clanker-state-of-<env>-<layer>` for the writes of an applier and
  `clanker-state-locks-of-<env>` for the locks.
- `applier-30-data` has `roles/cloudsql.admin` with an IAM condition: only an instance whose
  name starts with `clanker-<env>-30-`. It lists and reads instances with
  `roles/cloudsql.viewer`, which changes nothing. An environment name has no part `core` and
  no part of two digits, so this prefix matches no instance of another environment and no
  instance of the home. The condition has no clause for the project, so it is meant to fail
  closed: a right that Cloud SQL checks on the project, or on a resource that IAM Conditions
  do not cover (users, databases), is not granted on any instance. `30-data` needs no right
  on users: Cloud SQL sets the password of `postgres` when the layer creates the instance.
- The tests in `00-bootstrap/tests/scope.tftest.hcl` take each name and each prefix out of the
  rendered conditions and check that none matches a name of the home or of another
  environment, and that no condition has a clause on the type of a resource. They check
  that the write condition of each applier matches the state and the lock of its layer, and
  no object of another layer, of another environment or outside `<env>/<layer>/`. A mock
  provider cannot evaluate a condition, so the tests compare each rendered condition with
  its exact text and test its prefix. `scripts/verify/gcp-permissions-check.sh` evaluates the
  conditions on the names of `permissions.yaml`.

`applier-10-network` has `roles/compute.networkUser`, `roles/compute.viewer` and a custom
role of `00-bootstrap` that holds only `compute.addresses.setLabels` (the provider calls it
after it makes an address). The ID of the role is `clanker_<env>_address_labels`, with the
hyphens of the environment name changed to underscores. It can make an internal address in a
subnet and read the network. It does not have `roles/compute.publicIpAdmin`, which also
allows external addresses. It cannot change a network, a firewall,
a load balancer or an Artifact Registry repository. No agent identity can write to Artifact
Registry.

### How an applier gets access

1. The control plane mints a short access token for each job with `generateAccessToken`
   for the identity of the job.
2. Only `broker_principal`, the service account of the control plane, has
   `roles/iam.serviceAccountTokenCreator` on the agent service accounts. The binding is
   authoritative for that role, so OpenTofu removes other members. `broker_principal` cannot
   be an agent identity or the node account.
3. No binding has a time window, so no grant needs an IAM change.
4. No agent identity has a Cloud Run role, a token creator role, `run.executions.get`,
   `run.jobs.run`, `run.jobs.runWithOverrides` or `iam.serviceAccounts.getOpenIdToken`, so
   it cannot start a job, read an execution or mint an ID token. The tests in
   `00-bootstrap/tests/scope.tftest.hcl` read the permissions of each role from
   `role-permissions.yaml`.

### Guard

With `deny_guard = true` (the default), the deny policy `clanker-<env>-agent-guard` is
attached to the project. It applies to all agent service accounts and overrides each allow
binding. It denies these operations: set the project IAM policy, delete the project, create,
update or delete a custom role, create, delete or set the IAM policy of a service account,
create a service account key, and mint or sign a credential for a service account. As a
result, an applier cannot give itself standing access and cannot use a different service
account.

The identity that applies `00-bootstrap` with the guard needs `roles/iam.denyAdmin`, which
Google Cloud grants only on the organization. A person without that role can choose
`deny_guard = false`. Then the layer makes no deny policy, `permission_guard` is empty, the
output `deny_guard` is `false`, and the plan warns that only the allow bindings limit the
agent identities. The installer records that choice.

`clanker install --cloud gcp` applies `00-bootstrap` in its step 10, with the sign-in of the
person, and `clanker bootstrap --cloud gcp` runs the same code. The first run applies with a
local state and moves it to the prefix `<env_name>/00-bootstrap` of the state bucket. Then
it adds the outputs as a version of the secret `clanker-<env>-CLANKER_GCP_BOOTSTRAP`, which
the home stack makes. `clanker uninstall --cloud gcp` destroys the layers from `50-app`
down and then `00-bootstrap` before the home, and refuses while `20-cluster` or a layer above
it has resources.

## The empty states of the layers

The `gcs` backend keeps the state of a layer in `<env_name>/<layer>/default.tfstate`. When
that object does not exist, `tofu init` writes an empty state, also for the default
workspace (OpenTofu 1.13.11, `internal/backend/remote-state/gcs/backend_state.go`,
`StateMgr`). The `s3` backend on AWS does not do this for the default workspace. The planner
runs the code of a pull request, so it reads the state and writes only lock files: its
`tofu init` of a layer without a state fails with a 403. So `00-bootstrap`, which the
person applies, writes the empty state of each layer from `10-network` to `50-app`:

- The content is an empty state of format version 4: `serial` 0, a `lineage` from a
  `random_uuid` of the layer, no outputs and no resources, and `terraform_version` 1.10.0,
  the oldest OpenTofu that the layers accept. The first write of an applier keeps the
  lineage and sets `serial` 1. The removal and `clanker destroy --cloud gcp` count no
  resource in such a state, so they destroy nothing for the layer.
- The layer writes the object only where no state exists. It lists the buckets of the
  project, and the states below `<env>/` when the state bucket exists. A state that a person
  or an applier wrote before `00-bootstrap` had this code is theirs: the layer writes no
  object for that layer. `terraform_data.layer_state_found` keeps the answer of the first
  run with `ignore_changes`, so the layer keeps its own objects at each later run.
- After the first apply the applier of the layer owns the content. The object has
  `ignore_changes = all`: after an applier writes, the google provider 8.11.0 finds that the
  MD5 of the content differs and plans an update of `md5hash`, `crc32c` and `generation`,
  also with `content` and `detect_md5hash` in `ignore_changes`. With `all`, OpenTofu puts
  the prior values back over that plan, and a later run of `00-bootstrap` plans no change.
- `deletion_policy = "ABANDON"`: the destroy of `00-bootstrap` deletes no state of a layer.
  With `ttl_hours` above 0, `force_destroy` deletes them with the state bucket.
- The person needs `storage.buckets.list` on the project, which the installer tests in its
  step 2, and `storage.objects.list`, `storage.objects.create` and `storage.objects.get` on
  the state bucket (`permissions.yaml`).
- `tests/layer-states.tftest.hcl` checks the objects and their content with a mock provider.
  `tests/layer-state-refresh.tftest.hcl` plans the objects with the real google provider,
  which never reaches Google, after an applier wrote each state, and fails when the plan
  changes an object.

## Sizes and cost estimate

This is an estimate. It uses list prices for `us-central1` from memory, without discounts,
free tiers or taxes. Get current prices from the Google Cloud pricing calculator before you
use these numbers for a decision.

| Item | Size in `terraform.tfvars` | Per hour (USD) | Per month, 730 h (USD) |
|---|---|---|---|
| GKE cluster management fee | 1 zonal cluster | 0.10 | 73 |
| GKE nodes | 2 x `c4a-standard-2` (Arm) | 0.18 | 131 |
| Node boot disks | 2 x 30 GB Hyperdisk Balanced | 0.006 | 4 |
| Cloud SQL | `db-f1-micro`, 10 GB SSD, 7 backups | 0.015 | 11 |
| Filestore | `BASIC_HDD`, 1024 GiB | 0.224 | 164 |
| Internal load balancer forwarding rule | 1 rule | 0.025 | 18 |
| Buckets, Secret Manager, logs | Small volumes | 0.005 | 4 |
| **Total** | | **about 0.56** | **about 405** |

Notes:

- Filestore is the largest item. `BASIC_HDD` has a 1 TiB minimum and is the cheapest tier.
- The GKE free tier pays the management fee of one zonal cluster for each billing account.
  If it applies, the total is about 330 USD for each month.
- The network, its NAT gateway or proxy, and the image registry belong to the person and the
  installer, so they are not in the table. Network egress and load generator traffic are not
  in the table.

## What is validated and what is not

Validated, with no cloud credentials:

- `tofu fmt -check -recursive platform`
- `tofu init -backend=false`, `tofu validate` and `tofu test` (with `mock_provider "google"`)
  in each of the six roots, with no errors and no warnings.
  `00-bootstrap/tests/layer-state-refresh.tftest.hcl` uses the real google provider with a
  token that does not exist and a closed port as the endpoint of Cloud Storage
- Each `terraform.tfvars` sets no unknown variable. It sets each variable that has no
  default, except `env_name`, `state_location`, `broker_principal`, `project_id`, `region`
  and the inputs of `10-network` that name the network, the subnet, the ranges and the
  registry: the job gives them, because a value in the file replaces a `TF_VAR_*` value

Not done:

- `tofu validate` does not evaluate variable validation rules. The values in the
  `terraform.tfvars` files were compared with the rules by reading only.
- No destroy was done. The sandbox has a TTL, so test the teardown before you rely on it.

- No `tofu plan` and no `tofu apply`. No resource exists.
- The lifecycle rule of the state bucket was not tried. It deletes a noncurrent version that
  has 21 newer versions, because Cloud Storage counts the live version among the newer
  versions.
- The IAM role lists, the IAM conditions and the denied permissions are not tested against
  the real API. A role can be too small for its layer, and the deny policy API can refuse a
  permission name. In particular: that Cloud SQL checks the create of an instance on its
  name (Google documents create by name prefix as a use case of conditions; if Cloud SQL
  checks it on the project, the apply of `30-data` fails and gives no access), and that the
  condition gives no right on Cloud SQL users.
- The cluster is made with no default node pool. The provider documents that GKE
  `1.36.4-gke.1469000` and later permit this, so `kubernetes_version` must be `1.36` or later.
  This was not tested.
- The names of GKE versions, the Cloud SQL tier and the Filestore tier are not checked for
  availability in the project and region. `zones` are the first zones of the region, and
  C4A or T2A is not in every zone.
- Arm nodes: the taint setting `architecture_taint_behavior = "NONE"` (GKE documents it from
  `1.35.0-gke.2141000`), the Hyperdisk Balanced boot disk of C4A, and Shielded GKE nodes on
  Arm were not tried. The add-ons in `kube-system` and the charts of the packs were not run
  on Arm nodes.
- The internal load balancer: the annotations, GKE subsetting and the reserved address were
  not tried. The custom role for `compute.addresses.setLabels` was not created in Google
  Cloud; the offline check and `tofu test` pass.
- The existing network must give the nodes a path to the registries of the images of the
  packs that are not in Artifact Registry, for example Cloud NAT. The layer does not check
  this; the installer tests reachability.
- The conformance suite did not run.
- `modules/shared/platform` and `modules/shared/app` were stubs during validation.
