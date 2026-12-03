locals {
  layer     = "30-data"
  name      = "clanker-${var.env_name}"
  bootstrap = data.terraform_remote_state.bootstrap.outputs
  network   = data.terraform_remote_state.network.outputs
  cluster   = data.terraform_remote_state.cluster.outputs

  eks_token_args = [
    "eks", "token", "--cluster", local.cluster.cluster_name, "--region", var.region,
  ]

  # The provider puts these tags on each resource of this layer. A clanker_* tag wins over a
  # required tag with the same key.
  default_tags = merge(var.required_tags, {
    clanker_env   = var.env_name
    clanker_layer = local.layer
    clanker_ttl   = local.bootstrap.clanker_ttl
  })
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

provider "aws" {
  region = var.region

  default_tags {
    tags = local.default_tags
  }
}

# The rules of drift of the environment (docs/PLAN.md section 5.8): the Kubernetes provider
# ignores the label and annotation keys that another tool owns.
module "drift" {
  source = "../../../modules/shared/drift"
  file   = "${path.module}/../../../drift/${var.env_name}.json"
}

provider "kubernetes" {
  ignore_labels      = module.drift.ignore_labels
  ignore_annotations = module.drift.ignore_annotations

  host                   = local.cluster.cluster_endpoint
  cluster_ca_certificate = local.cluster.cluster_ca_certificate

  exec {
    api_version = "client.authentication.k8s.io/v1beta1"
    command     = var.eks_token_command
    args        = local.eks_token_args
  }
}

data "aws_caller_identity" "current" {}

module "postgres" {
  source = "../../../modules/aws/postgres"

  name                     = local.name
  engine_version           = var.postgres_version
  storage_gb               = var.postgres_storage_gb
  backup_retention_days    = var.backup_retention_days
  admin_username           = "postgres"
  vpc_id                   = local.network.network_id
  subnet_ids               = local.network.private_subnet_ids
  client_security_group_id = local.cluster.node_security_group_id
}

module "shared_fs" {
  source = "../../../modules/aws/shared-fs"

  name                     = local.name
  vpc_id                   = local.network.network_id
  subnet_ids               = local.network.private_subnet_ids
  client_security_group_id = local.cluster.node_security_group_id
}

resource "kubernetes_storage_class_v1" "rwx" {
  metadata {
    name = "efs-rwx"

    labels = {
      clanker_env   = var.env_name
      clanker_layer = local.layer
    }
  }

  storage_provisioner = "efs.csi.aws.com"
  reclaim_policy      = "Delete"
  volume_binding_mode = "Immediate"

  parameters = {
    provisioningMode = "efs-ap"
    fileSystemId     = module.shared_fs.file_system_id
    directoryPerms   = "770"
    basePath         = "/dynamic"
  }
}

# EKS makes the StorageClass gp2 in each new cluster, with the in-tree provisioner
# kubernetes.io/aws-ebs, which Kubernetes sends to the EBS CSI driver. The cluster has no
# such driver and every pack keeps its data on efs-rwx. The step deletes gp2 once for each
# cluster, so that no claim can ask for a gp2 volume later (#398). It keeps a class gp2 that
# a volume or a claim names, or that has another provisioner. The runner gives its own path
# in eks_token_command and the AWS keys of the job in the environment.
resource "terraform_data" "remove_gp2" {
  triggers_replace = [local.cluster.cluster_name, local.cluster.cluster_certificate_authority_data]

  provisioner "local-exec" {
    command = <<-EOT
      set -eu
      exec "$PROGRAM" eks remove-gp2 --cluster "$EKS_CLUSTER" --region "$EKS_REGION" \
        --server "$EKS_SERVER" --ca-data "$EKS_CA_DATA"
    EOT

    environment = {
      PROGRAM     = var.eks_token_command
      EKS_CLUSTER = local.cluster.cluster_name
      EKS_REGION  = var.region
      EKS_SERVER  = local.cluster.cluster_endpoint
      EKS_CA_DATA = local.cluster.cluster_certificate_authority_data
    }
  }
}

module "backup_bucket" {
  source = "../../../modules/aws/bucket"

  name          = "${local.name}-backup-${data.aws_caller_identity.current.account_id}"
  force_destroy = tonumber(local.bootstrap.clanker_ttl) > 0
}
