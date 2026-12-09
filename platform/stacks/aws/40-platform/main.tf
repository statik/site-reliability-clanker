locals {
  layer     = "40-platform"
  bootstrap = data.terraform_remote_state.bootstrap.outputs
  network   = data.terraform_remote_state.network.outputs
  cluster   = data.terraform_remote_state.cluster.outputs
  data      = data.terraform_remote_state.data.outputs

  eks_token_args = [
    "eks", "token", "--cluster", local.cluster.cluster_name, "--region", var.region,
  ]

  postgres_admin = jsondecode(data.aws_secretsmanager_secret_version.postgres_admin.secret_string)

  # The provider puts these tags on each resource of this layer. A clanker_* tag wins over a
  # required tag with the same key.
  default_tags = merge(var.required_tags, {
    clanker_env   = var.env_name
    clanker_layer = local.layer
    clanker_ttl   = local.bootstrap.clanker_ttl
  })

  # The service controller of the AWS cloud provider in EKS makes the load balancer of the
  # Envoy Service. These annotations make it an internal Network Load Balancer in the
  # private subnets of 10-network. Without the type annotation the controller makes a
  # Classic Load Balancer; without the internal annotation it is internet-facing. With
  # explicit subnets the controller needs no kubernetes.io/role/* tags on the subnets. The
  # controller calls AWS with the role of the cluster, not with this provider, so the
  # default tags reach the load balancer only through the tags annotation.
  load_balancer_subnets = join(",", local.network.private_subnet_ids)
  service_annotations = {
    "service.beta.kubernetes.io/aws-load-balancer-type"     = "nlb"
    "service.beta.kubernetes.io/aws-load-balancer-internal" = "true"
    "service.beta.kubernetes.io/aws-load-balancer-subnets"  = local.load_balancer_subnets
    "service.beta.kubernetes.io/aws-load-balancer-additional-resource-tags" = join(",", [
      for key, value in local.default_tags : "${key}=${value}"
    ])

    # The Service has externalTrafficPolicy Local: only a node with a ready Envoy pod passes
    # the health check, and Envoy sees the address of the client. Without cross-zone load
    # balancing, the NLB node of a zone sends only to the targets in that zone, so a zone
    # without a ready Envoy pod drops its part of the requests. With it, each NLB node
    # sends to the Envoy nodes of all zones. AWS charges inter-zone data for the requests
    # that cross. externalTrafficPolicy Cluster would also fix this, but it adds a hop
    # through kube-proxy, which can cross zones too, and Envoy no longer sees the client.
    "service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled" = "true"
  }
}

# Before the destroy of the claim of a pack, `clanker claim release` ends the pods that
# still mount it. It signs for the cluster with the AWS keys of the job, as the token command
# of the providers does.
locals {
  claim_release = {
    eks = {
      cluster = local.cluster.cluster_name
      region  = var.region
      server  = local.cluster.cluster_endpoint
      ca_data = local.cluster.cluster_certificate_authority_data
    }
  }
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

data "aws_secretsmanager_secret_version" "postgres_admin" {
  secret_id = local.data.postgres_admin_secret_ref
}

module "platform" {
  source = "../../../modules/shared/platform"

  env_name             = var.env_name
  packs                = var.packs
  workloads_namespaces = var.workloads_namespaces
  public_port          = var.public_port

  postgres_host           = local.data.postgres_host
  postgres_port           = local.data.postgres_port
  postgres_sslmode        = local.data.postgres_sslmode
  postgres_admin_password = local.postgres_admin.password
  rwx_storage_class       = local.data.rwx_storage_class
  shared_fs_capacity_gb   = local.data.shared_fs_capacity_gb

  # Envoy Gateway makes a Service of type LoadBalancer, and AWS gives that Service a load
  # balancer. Its DNS name does not exist before the apply: module.load_balancer waits for it.
  public_address = ""

  # The packs after the first answer at <name>.<app_domain>, through the record of dns.tf.
  app_domain = var.app_domain

  collector_endpoint = var.collector_endpoint
  collector_token    = var.collector_token

  pack_inputs          = var.pack_inputs
  pack_inputs_revision = var.pack_inputs_revision
  drift                = module.drift.platform

  service_annotations = local.service_annotations

  claim_release = local.claim_release
}

# Envoy Gateway makes the Envoy Service some seconds after the release of the Gateway, and
# the AWS service controller writes the DNS name of the NLB into its status later still. The
# first apply waits here for that name, so that public_address is never empty.
#
# The output envoy_service depends on the release of the Gateway, so the wait starts after
# that release. The module has no depends_on: with depends_on = [module.platform], each plan
# that adds or removes a pack read the Service only in the apply, and the record of dns.tf
# and public_address showed a change (#360).
module "load_balancer" {
  source = "../../../modules/aws/service-address"

  cluster_name     = local.cluster.cluster_name
  cluster_endpoint = local.cluster.cluster_endpoint
  cluster_ca_data  = local.cluster.cluster_certificate_authority_data
  region           = var.region
  service          = module.platform.envoy_service
  token_command    = var.eks_token_command
}
