locals {
  partition            = data.aws_partition.current.partition
  access_policy_prefix = "arn:${local.partition}:eks::aws:cluster-access-policy"
}

resource "aws_eks_cluster" "this" {
  name     = var.name
  version  = var.kubernetes_version
  role_arn = aws_iam_role.this["cluster"].arn

  # The default of the provider, which made each cluster, written out: a change makes a new
  # cluster, and tests/endpoint_update.tftest.hcl of 20-cluster needs it in the state.
  bootstrap_self_managed_addons = true

  access_config {
    authentication_mode                         = "API"
    bootstrap_cluster_creator_admin_permissions = true
  }

  # The private endpoint is the interfaces of the API server in the subnets, behind the
  # cluster security group. Without the public endpoint (#398), the name of the API server
  # resolves to their addresses in public DNS too, so a machine with a route into the
  # network reaches it. EKS keeps a list of public access ranges (0.0.0.0/0 by default),
  # which has no effect without the public endpoint.
  vpc_config {
    subnet_ids              = var.subnet_ids
    endpoint_private_access = true
    endpoint_public_access  = var.endpoint_public_access
  }

  upgrade_policy {
    support_type = "STANDARD"
  }

  depends_on = [aws_iam_role_policy_attachment.this, aws_iam_role_policy_attachment.scope]
}

# Provider default tags do not reach tag_specifications, so the template reads them here:
# the tags that the organization requires and the clanker_* tags of the layer.
data "aws_default_tags" "current" {}

# A managed node group without a launch template puts no tags on its instances. With this
# template, each RunInstances call of the node group carries the tags.
resource "aws_launch_template" "node" {
  name_prefix            = "${var.name}-node-"
  update_default_version = true

  # In a VPC that another account shares, EKS refuses a node group whose template names no
  # security group: the default group of the VPC belongs to the owner. The cluster security
  # group belongs to the account of the cluster. When the template names a group, EKS adds no
  # group of its own, so the template names the cluster security group.
  vpc_security_group_ids = [aws_eks_cluster.this.vpc_config[0].cluster_security_group_id]

  # With a launch template, EKS takes the disk size from the template only.
  block_device_mappings {
    device_name = "/dev/xvda"

    ebs {
      volume_size           = 20
      volume_type           = "gp3"
      encrypted             = true
      delete_on_termination = true
    }
  }

  # IMDSv2 only, with a hop limit of 1 (#212): a pod without the host network cannot reach
  # the instance metadata, so it cannot take the credentials of the node role. The pods that
  # need the node role run on the host network: the VPC CNI (aws-node), kube-proxy and the
  # agent of EKS Pod Identity. The controller of the EFS CSI driver gets its own role through
  # Pod Identity, and without IMDS it reads the zone and the region of its node from the
  # Kubernetes API (CSI_NODE_NAME).
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  dynamic "tag_specifications" {
    for_each = toset(["instance", "volume"])

    content {
      resource_type = tag_specifications.value
      tags          = data.aws_default_tags.current.tags
    }
  }
}

resource "aws_eks_node_group" "default" {
  cluster_name    = aws_eks_cluster.this.name
  node_group_name = "default"
  node_role_arn   = aws_iam_role.this["node"].arn
  subnet_ids      = var.subnet_ids

  version         = aws_eks_cluster.this.version
  release_version = var.node_image_version == "" ? null : var.node_image_version
  ami_type        = var.ami_type
  capacity_type   = "ON_DEMAND"
  instance_types  = [var.node_size]

  launch_template {
    id      = aws_launch_template.node.id
    version = aws_launch_template.node.latest_version
  }

  scaling_config {
    desired_size = var.node_count
    min_size     = var.node_count
    max_size     = var.node_count
  }

  update_config {
    max_unavailable = 1
  }

  depends_on = [aws_iam_role_policy_attachment.this, aws_iam_role_policy_attachment.scope]
}

resource "aws_eks_addon" "pod_identity_agent" {
  cluster_name = aws_eks_cluster.this.name
  addon_name   = "eks-pod-identity-agent"

  depends_on = [aws_eks_node_group.default]
}

resource "aws_eks_addon" "efs_csi_driver" {
  cluster_name = aws_eks_cluster.this.name
  addon_name   = "aws-efs-csi-driver"

  pod_identity_association {
    role_arn        = aws_iam_role.this["efs-csi"].arn
    service_account = local.efs_csi_service_account
  }

  depends_on = [aws_eks_addon.pod_identity_agent]
}

resource "aws_eks_access_entry" "this" {
  for_each = var.access_entries

  cluster_name  = aws_eks_cluster.this.name
  principal_arn = each.value.principal_arn
  type          = "STANDARD"
  kubernetes_groups = (
    length(each.value.kubernetes_groups) == 0 ? null : each.value.kubernetes_groups
  )
}

# An entry with only Kubernetes groups gets its rights from role bindings in the cluster.
resource "aws_eks_access_policy_association" "this" {
  for_each = { for key, entry in var.access_entries : key => entry if entry.policy != "" }

  cluster_name  = aws_eks_cluster.this.name
  principal_arn = aws_eks_access_entry.this[each.key].principal_arn
  policy_arn    = "${local.access_policy_prefix}/${each.value.policy}"

  access_scope {
    type       = length(each.value.namespaces) == 0 ? "cluster" : "namespace"
    namespaces = length(each.value.namespaces) == 0 ? null : each.value.namespaces
  }
}
