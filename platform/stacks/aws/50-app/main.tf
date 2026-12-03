locals {
  layer     = "50-app"
  bootstrap = data.terraform_remote_state.bootstrap.outputs
  network   = data.terraform_remote_state.network.outputs
  cluster   = data.terraform_remote_state.cluster.outputs
  data      = data.terraform_remote_state.data.outputs
  platform  = data.terraform_remote_state.platform.outputs

  # The provider puts these tags on each resource of this layer: today the deploy documents
  # of the host packs. A clanker_* tag wins over a required tag with the same key.
  default_tags = merge(var.required_tags, {
    clanker_env   = var.env_name
    clanker_layer = local.layer
    clanker_ttl   = local.bootstrap.clanker_ttl
  })

  eks_token_args = [
    "eks", "token", "--cluster", local.cluster.cluster_name, "--region", var.region,
  ]
}

data "terraform_remote_state" "bootstrap" {
  backend = "s3"

  config = {
    bucket = var.state_location
    key    = "${var.env_name}/00-bootstrap.tfstate"
    region = var.region
  }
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

data "terraform_remote_state" "data" {
  backend = "s3"

  config = {
    bucket = var.state_location
    key    = "${var.env_name}/30-data.tfstate"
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

# The module of each host pack writes its deploy document of Run Command
# (platform/modules/aws/host-app). A layer with only Helm packs makes no AWS resource.
provider "aws" {
  region = var.region

  default_tags {
    tags = local.default_tags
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

  # The PostgreSQL of the host packs: their database and role have the name of the pack.
  host_database = {
    host    = local.data.postgres_host
    port    = local.data.postgres_port
    sslmode = local.data.postgres_sslmode
  }
}
