data "aws_partition" "current" {}

# The roles of EKS, the nodes and the EFS CSI driver. They carry the permission boundary of
# the environment and the AWS managed policies below, which act on every resource of the
# account. The scope policy of 00-bootstrap keeps their EKS calls to this cluster, and the
# trust of the role of the EFS CSI driver is kept to this environment; see "The scope of the
# agent roles" in platform/stacks/aws/README.md (#212, #356).
locals {
  managed_policy_prefix = "arn:${data.aws_partition.current.partition}:iam::aws:policy"

  # The controller of the EFS CSI driver: the add-on installs it in kube-system.
  efs_csi_namespace       = "kube-system"
  efs_csi_service_account = "efs-csi-controller-sa"

  service_trust = {
    cluster = { service = "eks.amazonaws.com", actions = ["sts:AssumeRole"], session = {} }
    node    = { service = "ec2.amazonaws.com", actions = ["sts:AssumeRole"], session = {} }
    # EKS Pod Identity tags each session with the cluster, the namespace and the service
    # account of the pod. Only the controller of the driver in this cluster gets the role.
    efs-csi = {
      service = "pods.eks.amazonaws.com"
      actions = ["sts:AssumeRole", "sts:TagSession"]
      session = {
        eks-cluster-name           = var.name
        kubernetes-namespace       = local.efs_csi_namespace
        kubernetes-service-account = local.efs_csi_service_account
      }
    }
  }

  role_policies = {
    cluster-control-plane = { role = "cluster", policy = "AmazonEKSClusterPolicy" }
    node-worker           = { role = "node", policy = "AmazonEKSWorkerNodePolicy" }
    node-cni              = { role = "node", policy = "AmazonEKS_CNI_Policy" }
    node-image-pull       = { role = "node", policy = "AmazonEC2ContainerRegistryPullOnly" }
    efs-csi-driver = {
      role   = "efs-csi"
      policy = "service-role/AmazonEFSCSIDriverPolicy"
    }
  }
}

data "aws_iam_policy_document" "service_trust" {
  for_each = local.service_trust

  statement {
    effect  = "Allow"
    actions = each.value.actions

    principals {
      type        = "Service"
      identifiers = [each.value.service]
    }

    dynamic "condition" {
      for_each = each.value.session

      content {
        test     = "StringEquals"
        variable = "aws:RequestTag/${condition.key}"
        values   = [condition.value]
      }
    }
  }
}

resource "aws_iam_role" "this" {
  for_each = local.service_trust

  name                 = "${var.name}-${each.key}"
  path                 = var.role_path
  assume_role_policy   = data.aws_iam_policy_document.service_trust[each.key].json
  permissions_boundary = var.permissions_boundary_arn
}

resource "aws_iam_role_policy_attachment" "this" {
  for_each = local.role_policies

  role       = aws_iam_role.this[each.value.role].name
  policy_arn = "${local.managed_policy_prefix}/${each.value.policy}"
}

resource "aws_iam_role_policy_attachment" "scope" {
  for_each = local.service_trust

  role       = aws_iam_role.this[each.key].name
  policy_arn = var.scope_policy_arn
}
