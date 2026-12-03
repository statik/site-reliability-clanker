# The rules of drift of the environment (docs/PLAN.md section 5.8): the Kubernetes provider
# ignores the label and annotation keys that another tool owns.
module "drift" {
  source = "../../../modules/shared/drift"
  file   = "${path.module}/../../../drift/${var.env_name}.json"
}

# The runner supplies the cluster credential in KUBE_CONFIG_PATH. The access broker issues it.
provider "kubernetes" {
  ignore_labels      = module.drift.ignore_labels
  ignore_annotations = module.drift.ignore_annotations
}
provider "helm" {}

data "terraform_remote_state" "data" {
  backend = "local"
  config  = { path = "${var.state_location}/30-data.tfstate" }
}

locals {
  data_outputs = data.terraform_remote_state.data.outputs
  admin_ref    = split("/", local.data_outputs.postgres_admin_secret_ref)
}

data "kubernetes_secret_v1" "postgres_admin" {
  metadata {
    namespace = local.admin_ref[0]
    name      = local.admin_ref[1]
  }
}

module "platform" {
  source = "../../../modules/shared/platform"

  env_name                = var.env_name
  packs                   = var.packs
  workloads_namespaces    = var.workloads_namespaces
  public_port             = var.public_port
  postgres_host           = local.data_outputs.postgres_host
  postgres_port           = local.data_outputs.postgres_port
  postgres_sslmode        = local.data_outputs.postgres_sslmode
  postgres_admin_password = data.kubernetes_secret_v1.postgres_admin.data["password"]
  rwx_storage_class       = local.data_outputs.rwx_storage_class
  shared_fs_capacity_gb   = var.shared_fs_claim_gb
  node_port               = 30080
  public_address          = "localhost:${var.public_port}"
  collector_endpoint      = var.collector_endpoint
  collector_token         = var.collector_token
  pack_inputs             = var.pack_inputs
  pack_inputs_revision    = var.pack_inputs_revision
  drift                   = module.drift.platform

  # Public DNS answers every name under this domain with 127.0.0.1, where the host port
  # serves the gateway. CoreDNS answers them in the cluster with the Service of Envoy.
  app_domain          = "127-0-0-1.sslip.io"
  rewrite_cluster_dns = true

  # Before the destroy of the claim of a pack, `clanker claim release` ends the pods that
  # still mount it. It reads the kubeconfig that the runner gives in KUBE_CONFIG_PATH.
  claim_release = {}
}
