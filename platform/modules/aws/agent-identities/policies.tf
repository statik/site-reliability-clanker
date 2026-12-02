locals {
  state_prefix_arn   = "${var.state_bucket_arn}/${var.env_name}"
  rds_secret_arn     = "arn:${local.partition}:secretsmanager:*:${local.account_id}:secret:rds!*"
  workload_role_arn  = "${local.iam_arn_prefix}:role${local.workload_role_path}*"
  service_linked_arn = "${local.iam_arn_prefix}:role/aws-service-role/*"

  # The service-linked roles that a layer may create: service name => role name. Before EKS
  # creates a node group, it checks with the rights of the caller that its service-linked
  # role exists (iam:GetRole), so a layer may also read these roles, and no other.
  service_linked_roles = {
    "20-cluster" = {
      "autoscaling.amazonaws.com"   = "AWSServiceRoleForAutoScaling"
      "eks.amazonaws.com"           = "AWSServiceRoleForAmazonEKS"
      "eks-nodegroup.amazonaws.com" = "AWSServiceRoleForAmazonEKSNodegroup"
    }
    "30-data" = {
      "elasticfilesystem.amazonaws.com" = "AWSServiceRoleForAmazonElasticFileSystem"
      "rds.amazonaws.com"               = "AWSServiceRoleForRDS"
    }
  }
  service_linked_role_arns = {
    for layer, roles in local.service_linked_roles : layer => [
      for service, role in roles :
      "${local.iam_arn_prefix}:role/aws-service-role/${service}/${role}"
    ]
  }

  # RDS tags the admin secret that it manages with the ARN of its database. The database of
  # 30-data is clanker-<env>, so this tag names the one secret of this environment.
  rds_secret_owner_tag = "aws:ResourceTag/aws:rds:primaryDBInstanceArn"

  # The AWS managed policies that the cluster module attaches to the roles of the cluster, the
  # nodes and the EFS CSI driver. applier-20-cluster can attach no other policy.
  cluster_managed_policies = [
    for name in [
      "AmazonEKSClusterPolicy",
      "AmazonEKSWorkerNodePolicy",
      "AmazonEKS_CNI_Policy",
      "AmazonEC2ContainerRegistryPullOnly",
      "service-role/AmazonEFSCSIDriverPolicy",
    ] : "arn:${local.partition}:iam::aws:policy/${name}"
  ]
  security_group_edit = [
    "ec2:AuthorizeSecurityGroupEgress",
    "ec2:AuthorizeSecurityGroupIngress",
    "ec2:CreateSecurityGroup",
    "ec2:CreateTags",
    "ec2:DeleteSecurityGroup",
    "ec2:DeleteTags",
    "ec2:Describe*",
    "ec2:ModifySecurityGroupRules",
    "ec2:RevokeSecurityGroupEgress",
    "ec2:RevokeSecurityGroupIngress",
  ]
}

data "aws_iam_policy_document" "observer" {
  statement {
    sid    = "InventoryWithoutSecretValues"
    effect = "Allow"
    actions = [
      "ecr:Describe*",
      "ecr:List*",
      "eks:Describe*",
      "eks:List*",
      "elasticfilesystem:Describe*",
      "rds:Describe*",
    ]
    resources = ["*"]
  }
}

# The planner reads what `tofu plan` of layers 10 to 50 reads: the state of the environment,
# the configuration of the services of the layers (refresh and data sources), and the admin
# secret of the database of this environment for the plan of 40-platform. It reads no object
# of another bucket, no parameter, no other secret and no log event.
data "aws_iam_policy_document" "planner" {
  statement {
    sid       = "StateLock"
    effect    = "Allow"
    actions   = ["s3:PutObject", "s3:DeleteObject"]
    resources = ["${local.state_prefix_arn}/*.tflock"]
  }

  statement {
    sid       = "ReadTheStateOfThisEnvironment"
    effect    = "Allow"
    actions   = ["s3:GetObject"]
    resources = ["${local.state_prefix_arn}/*"]
  }

  # Bucket ARNs only: s3:Get* on a bucket reads its configuration, not its objects.
  statement {
    sid       = "ReadTheConfigurationOfTheBucketsOfThisEnvironment"
    effect    = "Allow"
    actions   = ["s3:Get*", "s3:ListBucket", "s3:ListTagsForResource"]
    resources = local.env_bucket_arns
  }

  statement {
    sid    = "ReadTheConfigurationOfTheServicesOfTheLayers"
    effect = "Allow"
    actions = [
      "ec2:Describe*",
      "eks:Describe*",
      "eks:List*",
      "elasticfilesystem:Describe*",
      "elasticfilesystem:ListTagsForResource",
      "elasticloadbalancing:Describe*",
      "iam:Get*",
      "iam:List*",
      "kms:DescribeKey",
      "rds:Describe*",
      "rds:ListTagsForResource",
      "sts:GetCallerIdentity",
    ]
    resources = ["*"]
  }

  statement {
    sid       = "DatabaseAdminSecretForThePlatformLayerPlan"
    effect    = "Allow"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [local.rds_secret_arn]

    condition {
      test     = "StringLike"
      variable = local.rds_secret_owner_tag
      values   = [local.env_database_arn]
    }
  }
}

data "aws_iam_policy_document" "debugger" {
  statement {
    sid       = "FindTheCluster"
    effect    = "Allow"
    actions   = ["eks:ListClusters"]
    resources = ["*"]
  }

  statement {
    sid       = "ReadTheClusterOfThisEnvironment"
    effect    = "Allow"
    actions   = ["eks:DescribeCluster"]
    resources = [local.env_cluster_arn]
  }
}

data "aws_iam_policy_document" "applier_state" {
  for_each = toset(var.applier_layers)

  statement {
    sid       = "ListState"
    effect    = "Allow"
    actions   = ["s3:ListBucket"]
    resources = [var.state_bucket_arn]
  }

  statement {
    sid       = "ReadStateOfAllLayers"
    effect    = "Allow"
    actions   = ["s3:GetObject"]
    resources = ["${local.state_prefix_arn}/*"]
  }

  statement {
    sid     = "WriteStateOfThisLayer"
    effect  = "Allow"
    actions = ["s3:PutObject", "s3:DeleteObject"]
    resources = [
      "${local.state_prefix_arn}/${each.key}.tfstate",
      "${local.state_prefix_arn}/${each.key}.tfstate.tflock",
    ]
  }
}

data "aws_iam_policy_document" "layer_10_network" {
  statement {
    sid       = "Network"
    effect    = "Allow"
    actions   = ["ec2:*"]
    resources = ["*"]
  }
}

data "aws_iam_policy_document" "layer_20_cluster" {
  statement {
    sid    = "ClusterAndNodes"
    effect = "Allow"
    actions = [
      "autoscaling:*",
      "ec2:*",
      "eks:*",
      "iam:GetPolicy",
      "iam:GetPolicyVersion",
      "kms:DescribeKey",
      "logs:*",
    ]
    resources = ["*"]
  }

  statement {
    sid       = "OnlyTheManagedPoliciesOfTheCluster"
    effect    = "Allow"
    actions   = ["iam:AttachRolePolicy"]
    resources = [local.workload_role_arn]

    condition {
      test     = "ArnEquals"
      variable = "iam:PolicyARN"
      values   = local.cluster_managed_policies
    }
  }

  statement {
    sid    = "RolesForTheClusterNodesAndPods"
    effect = "Allow"
    actions = [
      "iam:CreateRole",
      "iam:DeleteRole",
      "iam:DetachRolePolicy",
      "iam:GetRole",
      "iam:ListAttachedRolePolicies",
      "iam:ListInstanceProfilesForRole",
      "iam:ListRolePolicies",
      "iam:PassRole",
      "iam:TagRole",
      "iam:UntagRole",
      "iam:UpdateAssumeRolePolicy",
    ]
    resources = [local.workload_role_arn]
  }

  statement {
    sid       = "ServiceLinkedRoles"
    effect    = "Allow"
    actions   = ["iam:CreateServiceLinkedRole"]
    resources = [local.service_linked_arn]

    condition {
      test     = "StringEquals"
      variable = "iam:AWSServiceName"
      values   = keys(local.service_linked_roles["20-cluster"])
    }
  }

  statement {
    sid       = "ReadTheServiceLinkedRoles"
    effect    = "Allow"
    actions   = ["iam:GetRole"]
    resources = local.service_linked_role_arns["20-cluster"]
  }
}

data "aws_iam_policy_document" "layer_30_data" {
  statement {
    sid    = "DatabaseFileSystemBucketsAndSecrets"
    effect = "Allow"
    actions = concat(local.security_group_edit, [
      "ec2:CreateNetworkInterface",
      "ec2:DeleteNetworkInterface",
      "ec2:ModifyNetworkInterfaceAttribute",
      "elasticfilesystem:*",
      "kms:CreateGrant",
      "kms:Decrypt",
      "kms:DescribeKey",
      "kms:GenerateDataKey",
      "rds:*",
      "s3:*",
      "secretsmanager:*",
    ])
    resources = ["*"]
  }

  statement {
    sid       = "ServiceLinkedRoles"
    effect    = "Allow"
    actions   = ["iam:CreateServiceLinkedRole"]
    resources = [local.service_linked_arn]

    condition {
      test     = "StringEquals"
      variable = "iam:AWSServiceName"
      values   = keys(local.service_linked_roles["30-data"])
    }
  }

  statement {
    sid       = "ReadTheServiceLinkedRoles"
    effect    = "Allow"
    actions   = ["iam:GetRole"]
    resources = local.service_linked_role_arns["30-data"]
  }
}

data "aws_iam_policy_document" "layer_40_platform" {
  statement {
    sid       = "DatabaseAdminSecret"
    effect    = "Allow"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [local.rds_secret_arn]

    condition {
      test     = "StringLike"
      variable = local.rds_secret_owner_tag
      values   = [local.env_database_arn]
    }
  }

  statement {
    sid       = "ReadTheLoadBalancer"
    effect    = "Allow"
    actions   = ["elasticloadbalancing:Describe*"]
    resources = ["*"]
  }
}

data "aws_iam_policy_document" "layer_50_app" {
  statement {
    sid       = "FindTheCluster"
    effect    = "Allow"
    actions   = ["eks:DescribeCluster"]
    resources = [local.env_cluster_arn]
  }
}

locals {
  layer_policy_json = {
    "10-network"  = data.aws_iam_policy_document.layer_10_network.json
    "20-cluster"  = data.aws_iam_policy_document.layer_20_cluster.json
    "30-data"     = data.aws_iam_policy_document.layer_30_data.json
    "40-platform" = data.aws_iam_policy_document.layer_40_platform.json
    "50-app"      = data.aws_iam_policy_document.layer_50_app.json
  }
}

data "aws_iam_policy_document" "applier" {
  for_each = toset(var.applier_layers)

  source_policy_documents = [
    data.aws_iam_policy_document.applier_state[each.key].json,
    local.layer_policy_json[each.key],
  ]
}
