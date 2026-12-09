# The scope of the agent roles on the hosts that a layer makes (docs/PACKS.md part E): the
# Run Command documents, the commands, the parameters and the snapshots of the hosts. The
# third scope policy, clanker-<env>-scope-hosts.
#
# The names follow the layers: 40-platform names the fixed documents of a host
# clanker-<env>-kit-<pack>-<what>, 50-app names the deploy document of a pack
# clanker-<env>-deploy-<pack>, and the parameters of a host are below
# /clanker-host/<env>/<pack>/. A host carries the tag clanker_env, as each EC2 resource of a
# layer does.

locals {
  ssm_arn = "arn:${local.partition}:ssm:*:${local.account_id}"

  workload_profile_arn = "${local.iam_arn_prefix}:instance-profile${local.workload_role_path}*"

  host_documents        = "${local.ssm_arn}:document/${local.name_prefix}-*"
  host_kit_documents    = "${local.ssm_arn}:document/${local.name_prefix}-kit-*"
  host_deploy_documents = "${local.ssm_arn}:document/${local.name_prefix}-deploy-*"
  host_parameters       = "${local.ssm_arn}:parameter/clanker-host/${var.env_name}/*"
  host_instances        = "${local.ec2_arn}:instance/*"

  # The images of Ubuntu that Canonical publishes as public parameters. A public parameter
  # has no account in its ARN.
  ubuntu_image_parameters = (
    "arn:${local.partition}:ssm:*::parameter/aws/service/canonical/ubuntu/server/*"
  )

  # The fixed documents that each identity may send.
  kit_documents = {
    for what in ["read", "unit", "backup", "drill"] :
    what => "${local.ssm_arn}:document/${local.name_prefix}-kit-*-${what}"
  }
}

data "aws_iam_policy_document" "scope_hosts" {
  # A command names a document and the instances that run it. The second statement tests
  # the instances.
  statement {
    sid    = "DocumentsOfThisEnvironmentOnly"
    effect = "Deny"
    actions = [
      "ssm:CreateDocument", "ssm:DeleteDocument", "ssm:ModifyDocumentPermission",
      "ssm:SendCommand", "ssm:UpdateDocument", "ssm:UpdateDocumentDefaultVersion",
      "ssm:UpdateDocumentMetadata",
    ]
    not_resources = [local.host_documents, local.host_instances]
  }

  statement {
    sid       = "CommandsOnlyToHostsOfThisEnvironment"
    effect    = "Deny"
    actions   = ["ssm:SendCommand"]
    resources = [local.host_instances]

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/clanker_env"
      values   = [var.env_name]
    }
  }

  # No layer uses them, and each runs commands or documents outside the documents above.
  statement {
    sid    = "NoAssociationsOrAutomations"
    effect = "Deny"
    actions = [
      "ssm:CreateAssociation", "ssm:CreateAssociationBatch", "ssm:SendAutomationSignal",
      "ssm:StartAssociationsOnce", "ssm:StartAutomationExecution",
      "ssm:StartChangeRequestExecution", "ssm:UpdateAssociation",
    ]
    resources = ["*"]
  }

  statement {
    sid    = "ParametersOfThisEnvironmentOnly"
    effect = "Deny"
    actions = [
      "ssm:DeleteParameter", "ssm:DeleteParameters", "ssm:GetParameter",
      "ssm:GetParameterHistory", "ssm:GetParameters", "ssm:LabelParameterVersion",
      "ssm:PutParameter", "ssm:UnlabelParameterVersion",
    ]
    not_resources = [local.host_parameters, local.ubuntu_image_parameters]
  }

  statement {
    sid           = "TagsOnlyOnDocumentsAndParametersOfThisEnvironment"
    effect        = "Deny"
    actions       = ["ssm:AddTagsToResource", "ssm:RemoveTagsFromResource"]
    not_resources = [local.host_documents, local.host_parameters]
  }

  # CreateSnapshot names the volume, with its tags, and the new snapshot, with the tags of
  # the request only. So the two are tested apart; the snapshot ARN has no account.
  statement {
    sid       = "SnapshotsOnlyOfVolumesOfThisEnvironment"
    effect    = "Deny"
    actions   = ["ec2:CreateSnapshot"]
    resources = ["${local.ec2_arn}:volume/*"]

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/clanker_env"
      values   = [var.env_name]
    }

    condition {
      test     = local.direct_call.test
      variable = local.direct_call.variable
      values   = local.direct_call.values
    }
  }

  statement {
    sid       = "NewSnapshotsCarryTheTagOfThisEnvironment"
    effect    = "Deny"
    actions   = ["ec2:CreateSnapshot"]
    resources = ["arn:${local.partition}:ec2:*::snapshot/*"]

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

  # A volume from a snapshot holds the data of that snapshot.
  statement {
    sid       = "VolumesOnlyFromSnapshotsOfThisEnvironment"
    effect    = "Deny"
    actions   = ["ec2:CreateVolume"]
    resources = ["arn:${local.partition}:ec2:*::snapshot/*"]

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/clanker_env"
      values   = [var.env_name]
    }

    condition {
      test     = local.direct_call.test
      variable = local.direct_call.variable
      values   = local.direct_call.values
    }
  }

  # A copy or a shared snapshot or image takes the data of a host out of the environment.
  statement {
    sid    = "NoCopyOrSharingOfSnapshotsAndImages"
    effect = "Deny"
    actions = [
      "ec2:CopyImage", "ec2:CopySnapshot", "ec2:ModifyImageAttribute",
      "ec2:ModifySnapshotAttribute",
    ]
    resources = ["*"]
  }
}
