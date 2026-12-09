locals {
  protected_bucket_arns = [var.state_bucket_arn, var.evidence_bucket_arn]

  # The ARN of the parameter /src/prod/X is parameter/src/prod/X. GetParametersByPath names
  # the path itself, so both the path and everything below it are in the list.
  parameter_arn_prefix = "arn:${local.partition}:ssm:*:${local.account_id}:parameter"
  core_parameter_arns = [
    "${local.parameter_arn_prefix}${var.core_parameter_path}",
    "${local.parameter_arn_prefix}${var.core_parameter_path}/*",
  ]
}

data "aws_iam_policy_document" "boundary" {
  statement {
    sid    = "ServicesThatThePlatformUses"
    effect = "Allow"
    actions = [
      "autoscaling:*",
      "cloudwatch:*",
      "ec2:*",
      "ec2messages:*",
      "ecr:*",
      "eks:*",
      "eks-auth:*",
      "elasticfilesystem:*",
      "elasticloadbalancing:*",
      "iam:*",
      "kms:*",
      "logs:*",
      "rds:*",
      "s3:*",
      "secretsmanager:*",
      "ssm:*",
      "ssmmessages:*",
      "sts:GetCallerIdentity",
      "tag:Get*",
    ]
    resources = ["*"]
  }

  # Route 53 only for the record of the applications of the packs (dns.tf).
  dynamic "statement" {
    for_each = local.apps_record_rights

    content {
      sid       = "TheRecordOfTheApplicationsOnly"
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
    }
  }

  dynamic "statement" {
    for_each = local.apps_record_rights

    content {
      sid       = "ReadTheZoneOfTheApplications"
      effect    = "Allow"
      actions   = ["route53:GetChange", "route53:GetHostedZone", "route53:ListResourceRecordSets"]
      resources = [local.dns_zone_arn, local.dns_changes]
    }
  }

  # Hosts that a layer makes are reached with Run Command and documents of the core
  # (docs/PACKS.md E.10). No role with this boundary opens a shell on a host. The instance
  # role of a host has the boundary too and needs no session of its own.
  statement {
    sid       = "NoSessionsOnHosts"
    effect    = "Deny"
    actions   = ["ssm:ResumeSession", "ssm:StartSession"]
    resources = ["*"]
  }

  statement {
    sid    = "NoLongLivedIdentities"
    effect = "Deny"
    actions = [
      "iam:AddUserToGroup",
      "iam:AttachGroupPolicy",
      "iam:AttachUserPolicy",
      "iam:CreateAccessKey",
      "iam:CreateGroup",
      "iam:CreateLoginProfile",
      "iam:CreateOpenIDConnectProvider",
      "iam:CreateSAMLProvider",
      "iam:CreateUser",
      "iam:PutGroupPolicy",
      "iam:PutUserPolicy",
      "iam:UpdateAccessKey",
      "iam:UpdateLoginProfile",
    ]
    resources = ["*"]
  }

  statement {
    sid    = "NewRolesMustCarryThisBoundary"
    effect = "Deny"
    actions = [
      "iam:AttachRolePolicy",
      "iam:CreateRole",
      "iam:DeleteRolePolicy",
      "iam:DetachRolePolicy",
      "iam:PutRolePermissionsBoundary",
      "iam:PutRolePolicy",
    ]
    resources = ["*"]

    condition {
      test     = "StringNotEquals"
      variable = "iam:PermissionsBoundary"
      values   = [local.boundary_arn]
    }
  }

  statement {
    sid       = "NoBoundaryRemoval"
    effect    = "Deny"
    actions   = ["iam:DeleteRolePermissionsBoundary"]
    resources = ["*"]
  }

  # The scope policies of the agent roles (scope.tf) and of the roles of the cluster
  # (scope_workload.tf) are as much a guard as the boundary.
  statement {
    sid    = "NoBoundaryEdit"
    effect = "Deny"
    actions = [
      "iam:CreatePolicyVersion",
      "iam:DeletePolicy",
      "iam:DeletePolicyVersion",
      "iam:SetDefaultPolicyVersion",
    ]
    resources = concat([local.boundary_arn], local.scope_policy_arns, [local.workload_scope_arn])
  }

  statement {
    sid    = "NoChangeToAgentRoles"
    effect = "Deny"
    actions = [
      "iam:AttachRolePolicy",
      "iam:DeleteRole",
      "iam:DeleteRolePolicy",
      "iam:DetachRolePolicy",
      "iam:PassRole",
      "iam:PutRolePermissionsBoundary",
      "iam:PutRolePolicy",
      "iam:TagRole",
      "iam:UntagRole",
      "iam:UpdateAssumeRolePolicy",
      "iam:UpdateRole",
    ]
    resources = ["${local.iam_arn_prefix}:role${local.agent_role_path}*"]
  }

  statement {
    sid    = "NoChangeToStateAndEvidenceBuckets"
    effect = "Deny"
    actions = [
      "s3:DeleteBucket",
      "s3:DeleteBucketPolicy",
      "s3:PutBucketAcl",
      "s3:PutBucketPolicy",
      "s3:PutBucketPublicAccessBlock",
      "s3:PutBucketVersioning",
      "s3:PutEncryptionConfiguration",
      "s3:PutLifecycleConfiguration",
    ]
    resources = local.protected_bucket_arns
  }

  statement {
    sid       = "NoEvidenceDeletion"
    effect    = "Deny"
    actions   = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
    resources = ["${var.evidence_bucket_arn}/*"]
  }

  # The settings of the control plane include its signing key and its database URL. A plan
  # runs code from a pull request, so no agent role may read them.
  statement {
    sid       = "NoControlPlaneSettings"
    effect    = "Deny"
    actions   = ["ssm:GetParameter*"]
    resources = local.core_parameter_arns
  }

  # Parameter Store checks GetParametersByPath against the requested path only, so a
  # recursive read of / or of any parent of core_parameter_path would still return the
  # settings. No layer reads parameters by path, so the call is denied on every path. The
  # layers read and write only the parameters of their hosts (scope-hosts), and this
  # statement and the one before keep the settings of the control plane closed.
  statement {
    sid       = "NoParameterReadsByPath"
    effect    = "Deny"
    actions   = ["ssm:GetParametersByPath"]
    resources = ["*"]
  }

  # The job token of a runner is an environment override of ecs:RunTask. DescribeTasks shows
  # the overrides of a task, and ListTasks finds the tasks. The Allow statement above has no
  # ecs action, so this statement keeps it that way if a later change adds one.
  statement {
    sid       = "NoRunnerTaskDetails"
    effect    = "Deny"
    actions   = ["ecs:DescribeTasks", "ecs:ListTasks"]
    resources = ["*"]
  }
}

resource "aws_iam_policy" "boundary" {
  name        = local.boundary_name
  description = "Permission boundary for the Clanker agent roles and each role that they create."
  policy      = data.aws_iam_policy_document.boundary.json
}
