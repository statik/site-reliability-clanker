locals {
  roles = toset(["reader", "writer"])
}

data "aws_subnets" "private" {}

resource "aws_eks_cluster" "this" {
  name = "example"

  upgrade_policy {
    support_type = "STANDARD"
  }
}

resource "aws_s3_bucket" "logs" {
  count = var.log_buckets

  bucket = "example-logs-${count.index}"
}

resource "aws_iam_role" "from_local" {
  for_each = local.roles

  name = each.key
}

resource "aws_iam_role" "from_literal" {
  for_each = { first = 1, second = 2, third = 3 }

  name = each.key
}

module "nodes" {
  source = "../../../modules/nodes"

  size      = var.node_size
  instances = var.node_count
  subnets   = data.aws_subnets.private.ids
}

module "per_zone" {
  source   = "../../../modules/nodes"
  for_each = var.zones

  size      = "t4g.medium"
  instances = 1
}

module "pair" {
  source = "../../../modules/nodes"
  count  = 2

  size      = "t4g.medium"
  instances = 1
  database  = false
}

module "unknown_size" {
  source = "../../../modules/nodes"

  size      = "x9.metal"
  instances = 1
  database  = false
}

module "registry" {
  source  = "example/registry/aws"
  version = "1.0.0"
}
