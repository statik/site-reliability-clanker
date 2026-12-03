data "terraform_remote_state" "bootstrap" {
  backend = "gcs"

  config = {
    bucket = var.state_location
    prefix = "${var.env_name}/00-bootstrap"
  }
}

data "terraform_remote_state" "network" {
  backend = "gcs"

  config = {
    bucket = var.state_location
    prefix = "${var.env_name}/10-network"
  }
}

data "terraform_remote_state" "cluster" {
  backend = "gcs"

  config = {
    bucket = var.state_location
    prefix = "${var.env_name}/20-cluster"
  }
}

locals {
  labels = {
    clanker_env   = var.env_name
    clanker_layer = "30-data"
    clanker_ttl   = data.terraform_remote_state.bootstrap.outputs.clanker_ttl
  }
}

provider "google" {
  project = var.project_id
  region  = var.region

  default_labels = local.labels
}

data "google_client_config" "current" {}

# The rules of drift of the environment (docs/PLAN.md section 5.8): the Kubernetes provider
# ignores the label and annotation keys that another tool owns.
module "drift" {
  source = "../../../modules/shared/drift"
  file   = "${path.module}/../../../drift/${var.env_name}.json"
}

provider "kubernetes" {
  ignore_labels      = module.drift.ignore_labels
  ignore_annotations = module.drift.ignore_annotations

  host                   = data.terraform_remote_state.cluster.outputs.cluster_endpoint
  token                  = data.google_client_config.current.access_token
  cluster_ca_certificate = data.terraform_remote_state.cluster.outputs.cluster_ca_certificate
}

# The applier of this layer can change only the Cloud SQL instances whose name starts with
# clanker-<env>-30- (modules/gcp/agent-identities).
module "postgres" {
  source = "../../../modules/gcp/postgres"

  name         = "clanker-${var.env_name}-30-postgres"
  region       = var.region
  network_id   = data.terraform_remote_state.network.outputs.network_id
  admin_secret = data.terraform_remote_state.bootstrap.outputs.postgres_admin_secret

  postgres_version      = var.postgres_version
  storage_gb            = var.postgres_storage_gb
  backup_retention_days = var.backup_retention_days

  labels              = local.labels
  deletion_protection = var.deletion_protection
}

module "shared_file_system" {
  source = "../../../modules/gcp/shared-file-system"

  name                        = "${var.env_name}-shared"
  zone                        = data.terraform_remote_state.network.outputs.zones[0]
  network_id                  = data.terraform_remote_state.network.outputs.network_id
  private_services_range_name = data.terraform_remote_state.network.outputs.private_services_range_name
  capacity_gb                 = var.shared_fs_capacity_gb
  storage_class_name          = "clanker-rwx"
}
