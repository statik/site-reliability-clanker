locals {
  network  = data.terraform_remote_state.network.outputs
  cluster  = data.terraform_remote_state.cluster.outputs
  platform = data.terraform_remote_state.platform.outputs

  eks_token_args = [
    "eks", "token", "--cluster", local.cluster.cluster_name, "--region", var.region,
  ]
}

data "terraform_remote_state" "network" {
  backend = "s3"

  config = {
    bucket = var.state_location
    key    = "${var.env_name}/10-network.tfstate"
    region = var.region
  }
}

data "terraform_remote_state" "cluster" {
  backend = "s3"

  config = {
    bucket = var.state_location
    key    = "${var.env_name}/20-cluster.tfstate"
    region = var.region
  }
}

data "terraform_remote_state" "platform" {
  backend = "s3"

  config = {
    bucket = var.state_location
    key    = "${var.env_name}/40-platform.tfstate"
    region = var.region
  }
}

provider "helm" {
  kubernetes = {
    host                   = local.cluster.cluster_endpoint
    cluster_ca_certificate = local.cluster.cluster_ca_certificate

    exec = {
      api_version = "client.authentication.k8s.io/v1beta1"
      command     = var.eks_token_command
      args        = local.eks_token_args
    }
  }
}

# The inputs of the platform that the module of each pack gets. The control plane writes one
# file app-<name>.tf for each pack of the environment (internal/applayer), with the module
# app_<name> and the variables and outputs of that pack.
locals {
  app_platform = {
    cloud             = "aws"
    image_registry    = data.terraform_remote_state.network.outputs.image_registry
    gateway_name      = data.terraform_remote_state.platform.outputs.gateway_name
    gateway_namespace = data.terraform_remote_state.platform.outputs.gateway_namespace
    public_address    = data.terraform_remote_state.platform.outputs.public_address
    public_port       = data.terraform_remote_state.platform.outputs.public_port
    app_domain        = data.terraform_remote_state.platform.outputs.app_domain
  }
  admin_token = ""

  # The objects of each pack, from 40-platform. Until the update of the platform code to
  # several packs applies 40-platform, its state has the outputs of its one pack instead,
  # and the update plans this layer before that apply (docs/PACKS.md C.9).
  packs = try(data.terraform_remote_state.platform.outputs.packs, {
    (data.terraform_remote_state.platform.outputs.app_namespace) = {
      namespace           = data.terraform_remote_state.platform.outputs.app_namespace
      workloads_namespace = try(data.terraform_remote_state.platform.outputs.targets.workloads, "")
      secret_name         = data.terraform_remote_state.platform.outputs.app_secret_name
      shared_volume_claim = data.terraform_remote_state.platform.outputs.shared_volume_claim
    }
  })
}
