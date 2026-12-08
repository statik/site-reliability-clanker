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
