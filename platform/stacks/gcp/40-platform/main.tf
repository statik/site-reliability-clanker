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

data "terraform_remote_state" "data" {
  backend = "gcs"

  config = {
    bucket = var.state_location
    prefix = "${var.env_name}/30-data"
  }
}

# This layer makes no Google Cloud resource. The provider supplies the cluster token and
# reads the database password.
provider "google" {
  project = var.project_id
  region  = var.region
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

provider "helm" {
  kubernetes = {
    host                   = data.terraform_remote_state.cluster.outputs.cluster_endpoint
    token                  = data.google_client_config.current.access_token
    cluster_ca_certificate = data.terraform_remote_state.cluster.outputs.cluster_ca_certificate
  }
}

locals {
  network = data.terraform_remote_state.network.outputs

  # The GKE service controller makes the load balancer of the Envoy Service. These
  # annotations make it an internal passthrough Network Load Balancer with the internal
  # address that 10-network reserved in the existing subnet. The environment has no external
  # IP address.
  service_annotations = {
    "networking.gke.io/load-balancer-type"         = "Internal"
    "networking.gke.io/load-balancer-ip-addresses" = local.network.gateway_address_name
  }
}

data "google_secret_manager_secret_version" "postgres_admin" {
  secret = data.terraform_remote_state.data.outputs.postgres_admin_secret_ref
}

module "platform" {
  source = "../../../modules/shared/platform"

  env_name             = var.env_name
  packs                = var.packs
  workloads_namespaces = var.workloads_namespaces
  public_port          = var.public_port

  postgres_host           = data.terraform_remote_state.data.outputs.postgres_host
  postgres_port           = data.terraform_remote_state.data.outputs.postgres_port
  postgres_sslmode        = data.terraform_remote_state.data.outputs.postgres_sslmode
  postgres_admin_password = data.google_secret_manager_secret_version.postgres_admin.secret_data

  rwx_storage_class     = data.terraform_remote_state.data.outputs.rwx_storage_class
  shared_fs_capacity_gb = data.terraform_remote_state.data.outputs.shared_fs_capacity_gb

  public_address      = local.network.gateway_address
  service_annotations = local.service_annotations

  collector_endpoint = var.collector_endpoint
  collector_token    = var.collector_token

  pack_inputs          = var.pack_inputs
  pack_inputs_revision = var.pack_inputs_revision
  drift                = module.drift.platform
}
