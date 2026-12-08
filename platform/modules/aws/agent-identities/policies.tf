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
  # nodes and the EFS CSI driver.
  cluster_managed_policies = [
    for name in [
      "AmazonEKSClusterPolicy",
      "AmazonEKSWorkerNodePolicy",
      "AmazonEKS_CNI_Policy",
      "AmazonEC2ContainerRegistryPullOnly",
      "service-role/AmazonEFSCSIDriverPolicy",
    ] : "arn:${local.partition}:iam::aws:policy/${name}"
  ]
  # applier-20-cluster can attach no other policy to those roles than these and their scope.
  cluster_role_policies = concat(local.cluster_managed_policies, [local.workload_scope_arn])
  # The documents of the hosts, from the provider (ssm/document.go).
  document_edit = [
    "ssm:AddTagsToResource", "ssm:CreateDocument", "ssm:DeleteDocument",
    "ssm:DescribeDocument", "ssm:DescribeDocumentPermission", "ssm:GetDocument",
    "ssm:ListTagsForResource", "ssm:RemoveTagsFromResource", "ssm:UpdateDocument",
    "ssm:UpdateDocumentDefaultVersion",
  ]

  # The result of a command of Run Command, and whether the agent of a host is online. The
  # Service Authorization Reference gives no resource type for them.
  command_results = [
    "ssm:DescribeInstanceInformation", "ssm:GetCommandInvocation",
    "ssm:ListCommandInvocations",
  ]

  host_database_passwords = (
    "${local.ssm_arn}:parameter/clanker-host/${var.env_name}/*/database-password"
  )
  ec2_volumes   = "${local.ec2_arn}:volume/*"
  ec2_snapshots = "arn:${local.partition}:ec2:*::snapshot/*"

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

  # The refresh of the hosts of 40-platform and 50-app. Of the parameters of a host it reads
  # only the database password, which is in the state of 40-platform already; the values of
  # a person are below inputs/ and stay closed.
  statement {
    sid    = "ReadTheDocumentsOfTheHosts"
    effect = "Allow"
    actions = [
      "ssm:DescribeDocument", "ssm:DescribeDocumentPermission", "ssm:GetDocument",
      "ssm:ListTagsForResource",
    ]
    resources = [local.host_documents]
  }

  statement {
    sid       = "ReadTheParametersOfTheHosts"
    effect    = "Allow"
    actions   = ["ssm:GetParameter", "ssm:GetParameters", "ssm:ListTagsForResource"]
    resources = [local.host_database_passwords, local.ubuntu_image_parameters]
  }

  statement {
    sid       = "ListTheParameters"
    effect    = "Allow"
    actions   = ["ssm:DescribeParameters"]
    resources = ["*"]
  }

  # The refresh of the record of the applications of 40-platform (dns.tf).
  dynamic "statement" {
    for_each = local.apps_record_rights

    content {
      sid       = "ReadTheRecordOfTheApplications"
      effect    = "Allow"
      actions   = ["route53:GetHostedZone", "route53:ListResourceRecordSets"]
      resources = [local.dns_zone_arn]
    }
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

  statement {
    sid       = "ReadAHost"
    effect    = "Allow"
    actions   = ["ssm:SendCommand"]
    resources = [local.kit_documents["read"], local.host_instances]
  }

  statement {
    sid       = "ResultsOfTheCommands"
    effect    = "Allow"
    actions   = local.command_results
    resources = ["*"]
  }
}

# A runbook of a host pack: the fixed documents of the host, a snapshot of its data volume,
# and the volume of a restore drill, which carries the tag clanker_purpose = drill. On
# Kubernetes the runbook role needs no IAM policy: its sessions only sign the tokens of the
# cluster, and 40-platform gives it its rights there.
data "aws_iam_policy_document" "runbook" {
  statement {
    sid       = "RunTheFixedDocumentsOfAHost"
    effect    = "Allow"
    actions   = ["ssm:SendCommand"]
    resources = concat(values(local.kit_documents), [local.host_instances])
  }

  statement {
    sid       = "ResultsOfTheCommands"
    effect    = "Allow"
    actions   = local.command_results
    resources = ["*"]
  }

  statement {
    sid       = "FindTheVolumesAndSnapshots"
    effect    = "Allow"
    actions   = ["ec2:DescribeInstances", "ec2:DescribeSnapshots", "ec2:DescribeVolumes"]
    resources = ["*"]
  }

  statement {
    sid       = "SnapshotTheDataVolume"
    effect    = "Allow"
    actions   = ["ec2:CreateSnapshot"]
    resources = [local.ec2_volumes, local.ec2_snapshots]
  }

  statement {
    sid       = "AVolumeForADrill"
    effect    = "Allow"
    actions   = ["ec2:CreateVolume"]
    resources = [local.ec2_volumes, local.ec2_snapshots]

    condition {
      test     = "StringEquals"
      variable = "aws:RequestTag/clanker_purpose"
      values   = ["drill"]
    }
  }

  statement {
    sid       = "TagsOfTheNewSnapshotsAndVolumes"
    effect    = "Allow"
    actions   = ["ec2:CreateTags"]
    resources = [local.ec2_volumes, local.ec2_snapshots]

    condition {
      test     = "StringEquals"
      variable = "ec2:CreateAction"
      values   = ["CreateSnapshot", "CreateVolume"]
    }
  }

  statement {
    sid       = "AttachToTheHost"
    effect    = "Allow"
    actions   = ["ec2:AttachVolume", "ec2:DetachVolume"]
    resources = [local.host_instances]
  }

  statement {
    sid       = "OnlyTheVolumesOfADrill"
    effect    = "Allow"
    actions   = ["ec2:AttachVolume", "ec2:DeleteVolume", "ec2:DetachVolume"]
    resources = [local.ec2_volumes]

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/clanker_purpose"
      values   = ["drill"]
    }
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
    sid       = "OnlyThePoliciesOfTheCluster"
    effect    = "Allow"
    actions   = ["iam:AttachRolePolicy"]
    resources = [local.workload_role_arn]

    condition {
      test     = "ArnEquals"
      variable = "iam:PolicyARN"
      values   = local.cluster_role_policies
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

  # The alias record *.<app_domain> for the load balancer of Envoy (dns.tf). A create, an
  # update and a delete each change this one A record.
  dynamic "statement" {
    for_each = local.apps_record_rights

    content {
      sid       = "TheRecordOfTheApplications"
      effect    = "Allow"
      actions   = ["route53:ChangeResourceRecordSets"]
      resources = [local.dns_zone_arn]

      dynamic "condition" {
        for_each = local.apps_record_conditions

        content {
          test     = condition.value.test
          variable = condition.value.variable
          values   = condition.value.values
        }
      }

      condition {
        test     = "ForAllValues:StringEquals"
        variable = "route53:ChangeResourceRecordSetsRecordTypes"
        values   = ["A"]
      }
    }
  }

  dynamic "statement" {
    for_each = local.apps_record_rights

    content {
      sid       = "ReadTheZoneAndTheChangesOfTheRecord"
      effect    = "Allow"
      actions   = ["route53:GetChange", "route53:GetHostedZone", "route53:ListResourceRecordSets"]
      resources = [local.dns_zone_arn, local.dns_changes]
    }
  }

  # The machine of each host pack (docs/PACKS.md E.4): the instance, the data volume with its
  # final snapshot, the security group and the rule on the group of PostgreSQL. The provider
  # puts the default tags on the instance and its root volume in the RunInstances request.
  # The scope keeps each call to the resources with the tag of the environment.
  statement {
    sid    = "HostMachines"
    effect = "Allow"
    actions = concat(local.security_group_edit, [
      "ec2:AssociateIamInstanceProfile", "ec2:AttachVolume", "ec2:CreateSnapshot",
      "ec2:CreateVolume", "ec2:DeleteVolume", "ec2:DetachVolume",
      "ec2:DisassociateIamInstanceProfile", "ec2:ModifyInstanceAttribute",
      "ec2:ModifyInstanceMaintenanceOptions", "ec2:ModifyInstanceMetadataOptions",
      "ec2:ModifyVolume", "ec2:ReplaceIamInstanceProfileAssociation", "ec2:RunInstances",
      "ec2:StartInstances", "ec2:StopInstances", "ec2:TerminateInstances",
    ])
    resources = ["*"]
  }

  statement {
    sid    = "HostRoles"
    effect = "Allow"
    actions = [
      "iam:CreateRole", "iam:DeleteRole", "iam:DeleteRolePolicy", "iam:GetRole",
      "iam:GetRolePolicy", "iam:ListAttachedRolePolicies", "iam:ListInstanceProfilesForRole",
      "iam:ListRolePolicies", "iam:PutRolePolicy", "iam:TagRole", "iam:UntagRole",
      "iam:UpdateAssumeRolePolicy",
    ]
    resources = [local.workload_role_arn]
  }

  statement {
    sid       = "HostRolesOnlyForInstances"
    effect    = "Allow"
    actions   = ["iam:PassRole"]
    resources = [local.workload_role_arn]

    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["ec2.amazonaws.com"]
    }
  }

  statement {
    sid    = "HostInstanceProfiles"
    effect = "Allow"
    actions = [
      "iam:AddRoleToInstanceProfile", "iam:CreateInstanceProfile", "iam:DeleteInstanceProfile",
      "iam:GetInstanceProfile", "iam:ListInstanceProfileTags",
      "iam:RemoveRoleFromInstanceProfile", "iam:TagInstanceProfile", "iam:UntagInstanceProfile",
    ]
    resources = [local.workload_profile_arn]
  }

  statement {
    sid       = "TheFixedDocumentsOfTheHosts"
    effect    = "Allow"
    actions   = local.document_edit
    resources = [local.host_kit_documents]
  }

  statement {
    sid    = "TheParametersOfTheHosts"
    effect = "Allow"
    actions = [
      "ssm:AddTagsToResource", "ssm:DeleteParameter", "ssm:GetParameter", "ssm:GetParameters",
      "ssm:ListTagsForResource", "ssm:PutParameter", "ssm:RemoveTagsFromResource",
    ]
    resources = [local.host_parameters]
  }

  statement {
    sid       = "TheImageOfUbuntu"
    effect    = "Allow"
    actions   = ["ssm:GetParameter", "ssm:GetParameters"]
    resources = [local.ubuntu_image_parameters]
  }

  statement {
    sid       = "ListTheParameters"
    effect    = "Allow"
    actions   = ["ssm:DescribeParameters"]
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

  # The steps on the hosts (docs/PACKS.md E.5 to E.7): the deploy document of each host pack,
  # the commands of the steps, the snapshot before an upgrade, and the rule that opens the
  # port of a host to the cluster nodes.
  statement {
    sid       = "TheDeployDocumentsOfTheHosts"
    effect    = "Allow"
    actions   = local.document_edit
    resources = [local.host_deploy_documents]
  }

  statement {
    sid     = "RunTheSteps"
    effect  = "Allow"
    actions = ["ssm:SendCommand"]
    resources = [
      local.host_deploy_documents, local.kit_documents["unit"], local.host_instances,
    ]
  }

  statement {
    sid       = "ResultsOfTheCommands"
    effect    = "Allow"
    actions   = local.command_results
    resources = ["*"]
  }

  statement {
    sid    = "SnapshotsOfTheDataVolumes"
    effect = "Allow"
    actions = [
      "ec2:CreateSnapshot", "ec2:DeleteSnapshot", "ec2:DescribeInstances",
      "ec2:DescribeSnapshots", "ec2:DescribeVolumes",
    ]
    resources = ["*"]
  }

  statement {
    sid    = "TheRuleOfTheHostPort"
    effect = "Allow"
    actions = [
      "ec2:AuthorizeSecurityGroupIngress", "ec2:DescribeSecurityGroupRules",
      "ec2:DescribeSecurityGroups", "ec2:ModifySecurityGroupRules",
      "ec2:RevokeSecurityGroupIngress",
    ]
    resources = ["*"]
  }

  statement {
    sid       = "TagsOfTheNewSnapshotsAndRules"
    effect    = "Allow"
    actions   = ["ec2:CreateTags"]
    resources = ["*"]

    condition {
      test     = "StringEquals"
      variable = "ec2:CreateAction"
      values   = ["AuthorizeSecurityGroupIngress", "CreateSnapshot"]
    }
  }

  statement {
    sid       = "ListTheParameters"
    effect    = "Allow"
    actions   = ["ssm:DescribeParameters"]
    resources = ["*"]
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
