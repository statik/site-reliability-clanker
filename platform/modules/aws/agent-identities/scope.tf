# The scope of the agent roles: the account is shared with other teams, so no agent role may
# change, delete or read the data of a resource that this environment did not make.
#
# Two managed policies of Deny statements, attached to every agent role. They are not in the
# boundary, because the roles that 20-cluster creates for EKS, the nodes and the EFS CSI
# driver carry the boundary too: AWS and the controllers in the cluster use those roles, and
# the network interfaces, security group rules, load balancers and access points that they
# make carry no tag of the environment. Those roles have only the AWS managed policies in
# cluster_managed_policies (policies.tf).
#
# - scope: S3, IAM, EKS, RDS and CloudWatch Logs by name or path, Secrets Manager by the tag
#   that RDS puts on its secret, and KMS through AWS services only.
# - scope-tags: EC2, Elastic Load Balancing, Auto Scaling, EFS, ECR and CloudWatch by the
#   tag clanker_env, which every layer puts on what it creates (default_tags, the launch
#   template of the nodes, the annotations of the load balancer).
# - scope-hosts: the documents, commands, parameters and snapshots of the hosts that a layer
#   makes (scope_hosts.tf, docs/PACKS.md E.11).
#
# Three policies, because a managed policy holds at most 6,144 characters.
#
# The names follow the layers: 20-cluster names its cluster clanker-<env>, 30-data names its
# database and its subnet group clanker-<env> and its backup bucket
# clanker-<env>-backup-<account>.

locals {
  env_cluster_arn  = "arn:${local.partition}:eks:*:${local.account_id}:cluster/${local.name_prefix}"
  env_database_arn = "arn:${local.partition}:rds:*:${local.account_id}:db:${local.name_prefix}"
  backup_bucket    = "arn:${local.partition}:s3:::${local.name_prefix}-backup-${local.account_id}"

  env_bucket_arns = [var.state_bucket_arn, var.evidence_bucket_arn, local.backup_bucket]

  eks_arn  = "arn:${local.partition}:eks:*:${local.account_id}"
  rds_arn  = "arn:${local.partition}:rds:*:${local.account_id}"
  logs_arn = "arn:${local.partition}:logs:*:${local.account_id}:log-group"

  # The path ARNs of EKS calls (ClusterOfThisEnvironmentOnly): the REST path of the call below
  # the cluster of this environment, and /createaddon.
  env_eks_paths = [
    "${local.eks_arn}:/createaddon",
    "${local.eks_arn}:/clusters/${local.name_prefix}",
    "${local.eks_arn}:/clusters/${local.name_prefix}/*",
  ]

  # A call that an AWS service makes for the role, for example EFS when it makes the network
  # interface of a mount target, or RDS when it makes the secret of its admin. The service
  # acts only on what the scoped call named.
  direct_call = {
    test     = "BoolIfExists"
    variable = "aws:ViaAWSService"
    values   = ["false"]
  }

  ec2_arn = "arn:${local.partition}:ec2:*:${local.account_id}"

  # The creates that the layers use, in groups. A group tests the tag on the kinds of
  # resource that its creates make, and none of its creates names an existing resource of
  # one of those kinds: CreateSubnet names a VPC, so VPCs are in another group.
  creates_by_kind = {
    # These name no existing EC2 resource of the kinds of any group, or only a subnet and a
    # security group (CreateNetworkInterface).
    Ec2ResourcesAndFileSystems = {
      actions = [
        "ec2:AllocateAddress", "ec2:CreateDhcpOptions", "ec2:CreateInternetGateway",
        "ec2:CreateKeyPair", "ec2:CreateLaunchTemplate", "ec2:CreateNetworkInterface",
        "ec2:CreatePlacementGroup", "ec2:CreateVolume", "ec2:CreateVpc", "ec2:ImportKeyPair",
        "elasticfilesystem:CreateFileSystem",
      ]
      resources = concat([
        for kind in [
          "dhcp-options", "elastic-ip", "internet-gateway", "key-pair", "launch-template",
          "network-interface", "placement-group", "volume", "vpc",
        ] : "${local.ec2_arn}:${kind}/*"
      ], ["arn:${local.partition}:elasticfilesystem:*:${local.account_id}:file-system/*"])
    }
    # These name an existing VPC.
    ResourcesInAVpc = {
      actions = [
        "ec2:CreateEgressOnlyInternetGateway", "ec2:CreateNetworkAcl", "ec2:CreateRouteTable",
        "ec2:CreateSecurityGroup", "ec2:CreateSubnet",
      ]
      resources = [
        for kind in [
          "egress-only-internet-gateway", "network-acl", "route-table", "security-group", "subnet",
        ] : "${local.ec2_arn}:${kind}/*"
      ]
    }
    # These name an existing subnet, elastic IP, security group, launch template or key pair.
    ResourcesInASubnet = {
      actions   = ["ec2:CreateNatGateway", "ec2:RunInstances"]
      resources = ["${local.ec2_arn}:natgateway/*", "${local.ec2_arn}:instance/*"]
    }
  }
}

data "aws_iam_policy_document" "scope" {
  statement {
    sid           = "BucketsOfThisEnvironmentOnly"
    effect        = "Deny"
    actions       = ["s3:*"]
    not_resources = concat(local.env_bucket_arns, [for arn in local.env_bucket_arns : "${arn}/*"])
  }

  statement {
    sid    = "IamChangesOnlyToTheWorkloadRolesOfThisEnvironment"
    effect = "Deny"
    actions = [
      "iam:Add*", "iam:Attach*", "iam:Change*", "iam:Create*", "iam:Deactivate*", "iam:Delete*",
      "iam:Detach*", "iam:Disable*", "iam:Enable*", "iam:Pass*", "iam:Put*", "iam:Remove*",
      "iam:Reset*", "iam:Resync*", "iam:Set*", "iam:Tag*", "iam:Untag*", "iam:Update*",
      "iam:Upload*",
    ]
    not_resources = [local.workload_role_arn, local.workload_profile_arn, local.service_linked_arn]
  }

  statement {
    sid       = "RolesCarryTheTagOfThisEnvironment"
    effect    = "Deny"
    actions   = ["iam:CreateRole"]
    resources = ["*"]

    condition {
      test     = "StringNotEquals"
      variable = "aws:RequestTag/clanker_env"
      values   = [var.env_name]
    }
  }

  # See TheTagOfTheEnvironmentStays in scope_tags: the tag clanker_env of a role can only take
  # the name of this environment.
  statement {
    sid       = "TheTagOfTheEnvironmentStaysOnRoles"
    effect    = "Deny"
    actions   = ["iam:TagRole", "iam:UntagRole"]
    resources = ["*"]

    condition {
      test     = "ForAnyValue:StringEquals"
      variable = "aws:TagKeys"
      values   = ["clanker_env"]
    }

    condition {
      test     = "StringNotEquals"
      variable = "aws:RequestTag/clanker_env"
      values   = [var.env_name]
    }
  }

  # EKS checks some calls against path ARNs and not against the ARNs of the Service
  # Authorization Reference. The create of an add-on needed :/createaddon (#300, #301), which
  # names no cluster; CreateAddon also names the cluster ARN, and this statement still checks
  # that ARN. UpdateClusterConfig was refused on a resource outside this list while the
  # cluster ARN was in it (#398); which resource is not confirmed. The REST path of a call,
  # below /clusters/<cluster>, is the candidate that names the cluster
  # (platform/stacks/aws/permissions.yaml). These paths name the cluster of this environment,
  # so no other cluster passes. A path that names no cluster, such as :/updateclusterconfig,
  # could let the role change another cluster of the account, so it stays out until a live
  # call shows that EKS checks it.
  statement {
    sid    = "ClusterOfThisEnvironmentOnly"
    effect = "Deny"
    actions = [
      "eks:Associate*", "eks:Create*", "eks:Delete*", "eks:Deregister*", "eks:Disassociate*",
      "eks:Put*", "eks:Register*", "eks:Start*", "eks:Tag*", "eks:Untag*", "eks:Update*",
    ]
    not_resources = concat(local.env_eks_paths, [local.env_cluster_arn], [
      for kind in [
        "access-entry", "addon", "fargateprofile", "identityproviderconfig", "nodegroup",
        "podidentityassociation",
      ] : "${local.eks_arn}:${kind}/${local.name_prefix}/*"
    ])
  }

  # CreateDBInstance also names the default parameter group and option group of the engine.
  statement {
    sid    = "DatabaseOfThisEnvironmentOnly"
    effect = "Deny"
    actions = [
      "rds:Add*", "rds:Apply*", "rds:Authorize*", "rds:Backtrack*", "rds:Cancel*", "rds:Copy*",
      "rds:Create*", "rds:Delete*", "rds:Deregister*", "rds:Disable*", "rds:Download*",
      "rds:Enable*", "rds:Failover*", "rds:Modify*", "rds:Promote*", "rds:Purchase*",
      "rds:Reboot*", "rds:Register*", "rds:Remove*", "rds:Reset*", "rds:Restore*",
      "rds:Revoke*", "rds:Start*", "rds:Stop*", "rds:Switchover*",
    ]
    not_resources = [
      local.env_database_arn,
      "${local.rds_arn}:subgrp:${local.name_prefix}",
      "${local.rds_arn}:pg:default.*",
      "${local.rds_arn}:og:default:*",
    ]
  }

  # The log groups that the cluster and the database of this environment would write.
  statement {
    sid    = "LogsOfThisEnvironmentOnly"
    effect = "Deny"
    actions = [
      "logs:Associate*", "logs:Create*", "logs:Delete*", "logs:Disassociate*",
      "logs:FilterLogEvents", "logs:Get*", "logs:Put*", "logs:Start*", "logs:Stop*",
      "logs:Tag*", "logs:Unmask", "logs:Untag*", "logs:Update*",
    ]
    not_resources = [
      "${local.logs_arn}:/aws/eks/${local.name_prefix}/*",
      "${local.logs_arn}:/aws/rds/instance/${local.name_prefix}/*",
    ]
  }

  statement {
    sid       = "TheDatabaseSecretOfThisEnvironmentOnly"
    effect    = "Deny"
    actions   = ["secretsmanager:BatchGetSecretValue", "secretsmanager:GetSecretValue"]
    resources = ["*"]

    condition {
      test     = "StringNotLike"
      variable = local.rds_secret_owner_tag
      values   = [local.env_database_arn]
    }
  }

  # RDS makes and removes the admin secret of 30-data. No layer writes a secret itself.
  statement {
    sid    = "NoSecretChanges"
    effect = "Deny"
    actions = [
      "secretsmanager:Cancel*", "secretsmanager:Create*", "secretsmanager:Delete*",
      "secretsmanager:Put*", "secretsmanager:Remove*", "secretsmanager:Replicate*",
      "secretsmanager:Restore*", "secretsmanager:Rotate*", "secretsmanager:Stop*",
      "secretsmanager:Tag*", "secretsmanager:Untag*", "secretsmanager:Update*",
    ]
    resources = ["*"]

    condition {
      test     = local.direct_call.test
      variable = local.direct_call.variable
      values   = local.direct_call.values
    }
  }

  # RDS, EFS and EBS use the default keys of the account for the layers. No layer uses or
  # changes a key itself.
  statement {
    sid    = "KeysOnlyThroughAnAwsService"
    effect = "Deny"
    actions = [
      "kms:Cancel*", "kms:Connect*", "kms:Create*", "kms:Decrypt", "kms:Delete*", "kms:Derive*",
      "kms:Disable*", "kms:Disconnect*", "kms:Enable*", "kms:Encrypt", "kms:Generate*",
      "kms:Import*", "kms:Put*", "kms:ReEncrypt*", "kms:Replicate*", "kms:Retire*",
      "kms:Revoke*", "kms:Rotate*", "kms:Schedule*", "kms:Sign", "kms:Tag*", "kms:Untag*",
      "kms:Update*", "kms:Verify*",
    ]
    resources = ["*"]

    condition {
      test     = local.direct_call.test
      variable = local.direct_call.variable
      values   = local.direct_call.values
    }
  }
}

data "aws_iam_policy_document" "scope_tags" {
  # Changes to an EC2 resource that exists, and reads of the data of an instance. EKS makes the
  # security group of the cluster with the tag aws:eks:cluster-name, which no caller can set,
  # and 20-cluster adds one rule to it. A new security group rule has no tag yet, so rules are
  # left out: each rule call also names its group. The tag on create is in the next
  # statements, so tags on create (ec2:CreateAction) are left out too. The creates in this
  # statement (peering, endpoints, VPN, transit gateways, traffic mirrors, flow logs, spot
  # requests and fleets) are refused always: no layer makes them, and their new resource has
  # no tag yet.
  statement {
    sid    = "Ec2ResourcesOfThisEnvironmentOnly"
    effect = "Deny"
    actions = [
      "ec2:Accept*", "ec2:Assign*", "ec2:Associate*", "ec2:Attach*", "ec2:Authorize*",
      "ec2:Cancel*", "ec2:CreateClientVpn*", "ec2:CreateCustomerGateway", "ec2:CreateFleet",
      "ec2:CreateFlowLogs", "ec2:CreateImage", "ec2:CreateLaunchTemplateVersion",
      "ec2:CreateNetworkInterfacePermission", "ec2:CreateRoute", "ec2:CreateSnapshots",
      "ec2:CreateTags", "ec2:CreateTrafficMirror*",
      "ec2:CreateTransitGateway*", "ec2:CreateVpcEndpoint*", "ec2:CreateVpcPeeringConnection",
      "ec2:CreateVpn*", "ec2:Delete*",
      "ec2:Deregister*", "ec2:Detach*", "ec2:Disable*", "ec2:Disassociate*", "ec2:Enable*",
      "ec2:GetConsoleOutput", "ec2:GetConsoleScreenshot", "ec2:GetLaunchTemplateData",
      "ec2:GetPasswordData", "ec2:Modify*", "ec2:Monitor*", "ec2:Reboot*", "ec2:Reject*",
      "ec2:Release*", "ec2:Replace*", "ec2:RequestSpotInstances", "ec2:Reset*",
      "ec2:Restore*", "ec2:Revoke*", "ec2:SendDiagnosticInterrupt", "ec2:Start*", "ec2:Stop*",
      "ec2:Terminate*",
      "ec2:Unassign*", "ec2:Unmonitor*", "ec2:Update*",
    ]
    not_resources = ["arn:${local.partition}:ec2:*:*:security-group-rule/*"]

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/clanker_env"
      values   = [var.env_name]
    }

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/aws:eks:cluster-name"
      values   = [local.name_prefix]
    }

    condition {
      test     = "Null"
      variable = "ec2:CreateAction"
      values   = ["true"]
    }

    condition {
      test     = local.direct_call.test
      variable = local.direct_call.variable
      values   = local.direct_call.values
    }
  }

  # A create must carry the tag of this environment. The rule names the ARNs of the new
  # resources only: a create in the existing network also names its VPC and subnets, which
  # it does not change, and AWS gives aws:RequestTag for the new resources.
  dynamic "statement" {
    for_each = local.creates_by_kind

    content {
      sid       = "New${statement.key}CarryTheTagOfThisEnvironment"
      effect    = "Deny"
      actions   = statement.value.actions
      resources = statement.value.resources

      condition {
        test     = "StringNotEquals"
        variable = "aws:RequestTag/clanker_env"
        values   = [var.env_name]
      }

      condition {
        test     = local.direct_call.test
        variable = local.direct_call.variable
        values   = local.direct_call.values
      }
    }
  }

  # No layer makes a load balancer, an Auto Scaling group, a repository or an alarm: the
  # service controller of EKS makes the load balancer with the role of the cluster. So these
  # services take changes only on resources with the tag, and no create.
  statement {
    sid    = "OtherResourcesOfThisEnvironmentOnly"
    effect = "Deny"
    actions = [
      "autoscaling:Attach*", "autoscaling:Batch*", "autoscaling:Cancel*",
      "autoscaling:Complete*", "autoscaling:Create*", "autoscaling:Delete*",
      "autoscaling:Detach*", "autoscaling:Disable*", "autoscaling:Enable*",
      "autoscaling:Enter*", "autoscaling:Execute*", "autoscaling:Exit*", "autoscaling:Put*",
      "autoscaling:Record*", "autoscaling:Resume*", "autoscaling:Rollback*",
      "autoscaling:Set*", "autoscaling:Start*", "autoscaling:Suspend*",
      "autoscaling:Terminate*", "autoscaling:Update*", "cloudwatch:Delete*",
      "cloudwatch:Disable*", "cloudwatch:Enable*", "cloudwatch:Put*", "cloudwatch:Set*",
      "cloudwatch:Start*", "cloudwatch:Stop*", "cloudwatch:Tag*", "cloudwatch:Untag*",
      "ecr:BatchDeleteImage", "ecr:BatchGetImage", "ecr:CompleteLayerUpload", "ecr:Create*",
      "ecr:Delete*", "ecr:GetDownloadUrlForLayer", "ecr:InitiateLayerUpload", "ecr:Put*",
      "ecr:Replicate*", "ecr:Set*", "ecr:Start*", "ecr:Tag*", "ecr:Untag*", "ecr:Update*",
      "ecr:UploadLayerPart", "elasticfilesystem:Client*",
      "elasticfilesystem:CreateAccessPoint", "elasticfilesystem:CreateMountTarget",
      "elasticfilesystem:CreateReplicationConfiguration", "elasticfilesystem:Delete*",
      "elasticfilesystem:Modify*", "elasticfilesystem:Put*", "elasticfilesystem:Restore",
      "elasticfilesystem:Tag*", "elasticfilesystem:Untag*", "elasticfilesystem:Update*",
      "elasticloadbalancing:Add*", "elasticloadbalancing:Create*",
      "elasticloadbalancing:Delete*", "elasticloadbalancing:Deregister*",
      "elasticloadbalancing:Modify*", "elasticloadbalancing:Register*",
      "elasticloadbalancing:Remove*", "elasticloadbalancing:Set*",
    ]
    resources = ["*"]

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/clanker_env"
      values   = [var.env_name]
    }

    condition {
      test     = "Null"
      variable = "elasticfilesystem:CreateAction"
      values   = ["true"]
    }

    condition {
      test     = local.direct_call.test
      variable = local.direct_call.variable
      values   = local.direct_call.values
    }
  }

  # No agent role can remove the tag clanker_env or give it a value other than the name of
  # this environment. The rule tests the request, not the resource: when a create carries
  # tags, AWS also checks the tag action, and in that check the new resource already has the
  # tags of the request as its resource tags. A rule on aws:ResourceTag refused every create
  # with the tag (iam:CreateRole in 20-cluster). Which resources a tag action may touch at all
  # is decided by the statements above.
  statement {
    sid    = "TheTagOfTheEnvironmentStays"
    effect = "Deny"
    actions = [
      "autoscaling:CreateOrUpdateTags", "autoscaling:DeleteTags", "cloudwatch:TagResource",
      "cloudwatch:UntagResource", "ec2:CreateTags", "ec2:DeleteTags", "ecr:TagResource",
      "ecr:UntagResource", "eks:TagResource", "eks:UntagResource",
      "elasticfilesystem:TagResource", "elasticfilesystem:UntagResource",
      "elasticloadbalancing:AddTags", "elasticloadbalancing:RemoveTags", "logs:TagResource",
      "logs:UntagResource", "rds:AddTagsToResource", "rds:RemoveTagsFromResource",
    ]
    resources = ["*"]

    condition {
      test     = "ForAnyValue:StringEquals"
      variable = "aws:TagKeys"
      values   = ["clanker_env"]
    }

    condition {
      test     = "StringNotEquals"
      variable = "aws:RequestTag/clanker_env"
      values   = [var.env_name]
    }
  }
}

resource "aws_iam_policy" "scope" {
  for_each = local.scope_policy_names

  name        = each.value
  description = "Keeps the agent roles of ${var.env_name} to the resources of ${var.env_name}."
  policy = {
    names = data.aws_iam_policy_document.scope.json
    tags  = data.aws_iam_policy_document.scope_tags.json
    hosts = data.aws_iam_policy_document.scope_hosts.json
  }[each.key]
}
