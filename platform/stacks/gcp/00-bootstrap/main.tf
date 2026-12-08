locals {
  # A label value cannot contain a timestamp, so the label holds the lifetime.
  clanker_ttl = var.ttl_hours == 0 ? "none" : "${var.ttl_hours}h"

  required_services = [
    "artifactregistry.googleapis.com",
    "cloudresourcemanager.googleapis.com",
    "compute.googleapis.com",
    "container.googleapis.com",
    "file.googleapis.com",
    "iam.googleapis.com",
    "iamcredentials.googleapis.com",
    "logging.googleapis.com",
    "monitoring.googleapis.com",
    "secretmanager.googleapis.com",
    "servicenetworking.googleapis.com",
    "sqladmin.googleapis.com",
    "storage.googleapis.com",
  ]
}

provider "google" {
  project = var.project_id
  region  = var.region

  default_labels = {
    clanker_env   = var.env_name
    clanker_layer = "00-bootstrap"
    clanker_ttl   = local.clanker_ttl
  }
}

resource "google_project_service" "required" {
  for_each = toset(local.required_services)

  project            = var.project_id
  service            = each.key
  disable_on_destroy = false
}

# Each write of a state makes a noncurrent version. The bucket keeps the 20 newest of each
# object, the default of the module. The evidence and backup buckets keep every version.
# The destroy of an environment with a TTL deletes the objects with the buckets, as on AWS:
# the state bucket still holds the empty states of the layers and their old versions when
# this layer goes. An environment with no TTL keeps them until a person empties the bucket.
module "state_bucket" {
  source = "../../../modules/gcp/object-storage"

  name          = var.state_location
  location      = var.region
  force_destroy = var.ttl_hours > 0

  depends_on = [google_project_service.required]
}

# The empty state of each layer above this one. The gcs backend keeps the state of a layer in
# <env_name>/<layer>/default.tfstate. When that object does not exist, `tofu init` writes an
# empty state, also for the default workspace (OpenTofu 1.13.11,
# internal/backend/remote-state/gcs/backend_state.go, func (b *Backend) StateMgr). The
# planner runs the code of a pull request and may write only lock files, so its init fails
# there. This layer, which the person applies, writes the empty state before the first plan.
locals {
  layer_states = {
    for layer in module.agent_identities.layers :
    layer => "${var.env_name}/${layer}/default.tfstate"
  }

  state_bucket_exists = contains(
    data.google_storage_buckets.state.buckets[*].name, var.state_location,
  )
  states_in_bucket = flatten(
    data.google_storage_bucket_objects.layer_states[*].bucket_objects[*].name,
  )
}

# The states in the bucket. Before the first apply the bucket does not exist, and a list of
# its objects fails; a list of the buckets of the project does not. The plan must know which
# objects to write, so the reads have no depends_on: OpenTofu would defer them to the apply
# while the bucket or an API of the project has a change.
data "google_storage_buckets" "state" {
  project = var.project_id
  prefix  = var.state_location
}

data "google_storage_bucket_objects" "layer_states" {
  count = local.state_bucket_exists ? 1 : 0

  bucket     = var.state_location
  match_glob = "${var.env_name}/*/default.tfstate"
}

# Whether the bucket held the state of the layer when this layer first ran with this code. A
# state that a person or an applier wrote before then is theirs: this layer writes no object
# for that layer. ignore_changes keeps the first answer, because at each later run the bucket
# holds the state that this layer wrote. No job writes the state of a layer that has none
# between the plan and the apply of this layer: a job applies only a plan of the planner,
# and that plan needs the state.
resource "terraform_data" "layer_state_found" {
  for_each = local.layer_states

  input = contains(local.states_in_bucket, each.value)

  lifecycle {
    ignore_changes = [input]
  }
}

resource "random_uuid" "layer_state_lineage" {
  for_each = toset([
    for layer, found in terraform_data.layer_state_found : layer if !found.input
  ])
}

# An empty state of format version 4. OpenTofu needs the version, and terraform_version must
# be a version string (internal/states/statefile/version4.go, prepareStateV4); 1.10.0 is
# the oldest OpenTofu that the layers accept. The first write of an applier keeps the
# lineage and sets serial 1.
#
# After the first apply the applier of the layer owns the content, and this layer must not
# write the object again. After an applier writes, the provider (8.11.0,
# storage/resource_storage_bucket_object.go, resourceStorageBucketObjectCustomizeDiff) finds
# that the MD5 of content differs from the object, and plans an update of md5hash, crc32c and
# generation, also with content and detect_md5hash in ignore_changes. OpenTofu warns when
# ignore_changes names a computed attribute, and all puts the prior value of every attribute
# back over the plan of a provider with the legacy type system, as this one
# (internal/tofu/node_resource_abstract_instance.go). With all, a run after an applier wrote
# plans no change. ABANDON: a destroy of this layer deletes no state; force_destroy of the
# bucket deletes them with it.
resource "google_storage_bucket_object" "layer_state" {
  for_each = random_uuid.layer_state_lineage

  bucket = module.state_bucket.name
  name   = local.layer_states[each.key]
  content = jsonencode({
    version           = 4
    terraform_version = "1.10.0"
    serial            = 0
    lineage           = each.value.result
    outputs           = {}
    resources         = []
  })
  deletion_policy = "ABANDON"

  lifecycle {
    ignore_changes = all
  }
}

module "evidence_bucket" {
  source = "../../../modules/gcp/object-storage"

  name                = "${var.project_id}-${var.env_name}-evidence"
  location            = var.region
  force_destroy       = var.ttl_hours > 0
  noncurrent_versions = null

  depends_on = [google_project_service.required]
}

# This layer makes the backup bucket of 30-data and the secret of its database password, so
# that no agent identity needs a role on the buckets or the secrets of the whole project.
# Secret Manager checks the create of a secret on the project, so a condition on the name
# cannot allow it, and no Google Cloud document says that one can allow the create of a
# bucket.
module "backup_bucket" {
  source = "../../../modules/gcp/object-storage"

  name                = "${var.project_id}-${var.env_name}-backup"
  location            = var.region
  force_destroy       = var.ttl_hours > 0
  noncurrent_versions = null

  depends_on = [google_project_service.required]
}

resource "google_secret_manager_secret" "postgres_admin" {
  project   = var.project_id
  secret_id = "clanker-${var.env_name}-postgres-admin"

  replication {
    user_managed {
      replicas {
        location = var.region
      }
    }
  }

  depends_on = [google_project_service.required]
}

module "agent_identities" {
  source = "../../../modules/gcp/agent-identities"

  project_id            = var.project_id
  env_name              = var.env_name
  state_bucket          = module.state_bucket.name
  broker_principal      = var.broker_principal
  postgres_admin_secret = google_secret_manager_secret.postgres_admin.secret_id
  deny_guard            = var.deny_guard

  depends_on = [google_project_service.required]
}

# A plan without the deny policy warns with this message. The installer records the choice.
check "deny_guard" {
  assert {
    condition     = var.deny_guard
    error_message = "deny_guard is false: no IAM deny policy covers the agent identities of ${var.env_name}. Only their allow bindings limit them. The person chose this."
  }
}
