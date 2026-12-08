locals {
  layer      = "20-cluster"
  bootstrap  = data.terraform_remote_state.bootstrap.outputs
  network    = data.terraform_remote_state.network.outputs
  identities = local.bootstrap.identities

  cluster_admin = "AmazonEKSClusterAdminPolicy"

  # 00-bootstrap makes this policy for the roles of the cluster (scope_workload.tf of
  # modules/aws/agent-identities), and only then may applier-20-cluster attach it.
  workload_scope_arn = format("arn:%s:iam::%s:policy/clanker-%s-scope-workload",
  data.aws_partition.current.partition, data.aws_caller_identity.current.account_id, var.env_name)

  # The provider puts these tags on each resource of this layer. A clanker_* tag wins over a
  # required tag with the same key.
  default_tags = merge(var.required_tags, {
    clanker_env   = var.env_name
    clanker_layer = local.layer
    clanker_ttl   = local.bootstrap.clanker_ttl
  })

  # The Kubernetes groups of the debugger and runbook roles. They have no access policy:
  # 40-platform binds each group to the rights of the identity in the application namespace,
  # which this layer does not know.
  debugger_group = "clanker-debugger"
  runbook_group  = "clanker-runbook"

  # The role that applies this layer creates the cluster, and EKS makes it a cluster admin.
  access_entries = {
    observer = {
      principal_arn = local.identities["observer"]
      policy        = "AmazonEKSViewPolicy"
      namespaces    = []
    }
    planner = {
      principal_arn = local.identities["planner"]
      policy        = "AmazonEKSAdminViewPolicy"
      namespaces    = []
    }
    debugger = {
      principal_arn     = local.identities["debugger"]
      kubernetes_groups = [local.debugger_group]
    }
    runbook = {
      principal_arn     = local.identities["runbook"]
      kubernetes_groups = [local.runbook_group]
    }
    applier-30-data = {
      principal_arn = local.identities["applier-30-data"]
      policy        = local.cluster_admin
      namespaces    = []
    }
    applier-40-platform = {
      principal_arn = local.identities["applier-40-platform"]
      policy        = local.cluster_admin
      namespaces    = []
    }
    applier-50-app = {
      principal_arn = local.identities["applier-50-app"]
      policy        = local.cluster_admin
      namespaces    = []
    }
  }

  # The operator can remove the environment after the sessions of the agent roles end.
  operator_entry = var.operator_principal_arn == "" ? {} : {
    operator = {
      principal_arn = var.operator_principal_arn
      policy        = local.cluster_admin
      namespaces    = []
    }
  }
}

data "aws_caller_identity" "current" {}

data "aws_partition" "current" {}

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

provider "aws" {
  region = var.region

  default_tags {
    tags = local.default_tags
  }
}

module "cluster" {
  source = "../../../modules/aws/cluster"

  name                     = "clanker-${var.env_name}"
  kubernetes_version       = var.kubernetes_version
  node_image_version       = var.node_image_version
  node_count               = var.node_count
  node_size                = var.node_size
  ami_type                 = var.node_ami_type
  subnet_ids               = local.network.private_subnet_ids
  endpoint_public_access   = false
  role_path                = local.bootstrap.workload_role_path
  permissions_boundary_arn = local.bootstrap.permission_guard
  scope_policy_arn         = local.workload_scope_arn
  access_entries           = merge(local.access_entries, local.operator_entry)
}

# The API server has a private endpoint only (#398), and the security group of the cluster
# decides who reaches it. EKS makes that group with a rule for the nodes. These rules admit
# port 443 from the address ranges of the network, as the load balancer of the home stack
# does: the runners and the core run there, and so does a router that brings people in.
# They also admit the access ranges of the installation and the security groups of the core,
# the runners and the router, which CLANKER_AWS_LAYER_VARIABLES gives. A person's machine
# needs the API server for the removal of the environment (#191).
#
# The rules attach to the group that the cluster gives, so an apply that turns the public
# endpoint off on a cluster that exists makes the new rules after that update. The rule for
# the ranges of the network exists already and does not change, so the runners, the core and
# a router in the network keep their path through the update.
data "aws_vpc" "network" {
  id = local.network.network_id
}

resource "aws_vpc_security_group_ingress_rule" "api_from_network" {
  for_each = toset(data.aws_vpc.network.cidr_block_associations[*].cidr_block)

  security_group_id = module.cluster.node_security_group_id
  description       = "Kubernetes API from the network, for the runners of the control plane"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  cidr_ipv4         = each.value
}

# A range of the network has its rule above, and AWS refuses a second rule with the same
# range.
resource "aws_vpc_security_group_ingress_rule" "api_from_range" {
  for_each = setsubtract(toset(var.cluster_api_cidrs),
  toset(data.aws_vpc.network.cidr_block_associations[*].cidr_block))

  security_group_id = module.cluster.node_security_group_id
  description       = "Kubernetes API from an access range of the installation"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  cidr_ipv4         = each.value
}

resource "aws_vpc_security_group_ingress_rule" "api_from_group" {
  for_each = toset(var.cluster_api_security_group_ids)

  security_group_id            = module.cluster.node_security_group_id
  description                  = "Kubernetes API from the core, the runners or the router"
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
  referenced_security_group_id = each.value
}
