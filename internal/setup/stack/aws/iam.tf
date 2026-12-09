# The role of the core is the broker principal of 00-bootstrap: only it can assume the agent
# roles. The runner has an execution role and no task role, so a job has no AWS credential
# unless the broker gives it one.

locals {
  # 00-bootstrap names the agent roles clanker-<env>-<identity> on this path.
  agent_role_arns = "arn:${local.partition}:iam::${local.account_id}:role/clanker/${local.name}-*"
  # The applier roles of the layers that the agent roles apply.
  applier_role_arns = [
    for layer in ["10-network", "20-cluster", "30-data", "40-platform", "50-app"] :
    "arn:${local.partition}:iam::${local.account_id}:role/clanker/${local.name}-applier-${layer}"
  ]
  # The scope policies that 00-bootstrap attaches to each agent role.
  scope_policy_arns = [
    for part in ["scope", "scope-tags", "scope-hosts"] :
    "arn:${local.partition}:iam::${local.account_id}:policy/${local.name}-${part}"
  ]

  ecs_arn             = "arn:${local.partition}:ecs:${local.arn_suffix}"
  cluster_arn         = "${local.ecs_arn}:cluster/${local.name}"
  runner_family       = "${local.name}-runner"
  runner_family_arn   = "${local.ecs_arn}:task-definition/${local.runner_family}:*"
  runner_task_arns    = "${local.ecs_arn}:task/${local.name}/*"
  runner_log_group    = "/clanker/${var.env_name}/runner"
  keycloak_log_group  = "/clanker/${var.env_name}/keycloak"
  log_group_arn       = "arn:${local.partition}:logs:${local.arn_suffix}:log-group"
  runner_logs_arn     = "${local.log_group_arn}:${local.runner_log_group}:*"
  keycloak_logs_arn   = "${local.log_group_arn}:${local.keycloak_log_group}:*"
  ecs_tasks_principal = "ecs-tasks.amazonaws.com"
}

data "aws_iam_policy_document" "ec2_trust" {
  statement {
    effect  = "Allow"
    actions = ["sts:AssumeRole"]

    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

data "aws_iam_policy_document" "ecs_tasks_trust" {
  statement {
    effect  = "Allow"
    actions = ["sts:AssumeRole"]

    principals {
      type        = "Service"
      identifiers = [local.ecs_tasks_principal]
    }
  }
}

resource "aws_iam_role" "core" {
  name               = "${local.name}-core"
  description        = "The core of S.R.C. ${var.env_name}: the broker of the agent roles"
  assume_role_policy = data.aws_iam_policy_document.ec2_trust.json
}

resource "aws_iam_instance_profile" "core" {
  name = "${local.name}-core"
  role = aws_iam_role.core.name
}

data "aws_iam_policy_document" "core" {
  # GetParametersByPath names the path. The ARNs below it cover each parameter.
  statement {
    sid     = "ReadTheSettings"
    effect  = "Allow"
    actions = ["ssm:GetParametersByPath"]
    resources = [
      "${local.parameter_arn}${local.parameter_path}",
      "${local.parameter_arn}${local.parameter_path}/*",
    ]
  }

  statement {
    sid       = "DecryptTheSettings"
    effect    = "Allow"
    actions   = ["kms:Decrypt"]
    resources = [aws_kms_key.settings.arn]
  }

  statement {
    sid       = "AssumeTheAgentRoles"
    effect    = "Allow"
    actions   = ["sts:AssumeRole", "sts:TagSession"]
    resources = [local.agent_role_arns]
  }

  statement {
    sid       = "StartRunners"
    effect    = "Allow"
    actions   = ["ecs:RunTask"]
    resources = [local.runner_family_arn]

    condition {
      test     = "ArnEquals"
      variable = "ecs:cluster"
      values   = [local.cluster_arn]
    }
  }

  # RunTask with tags needs ecs:TagResource on the new task.
  statement {
    sid       = "WatchAndStopRunners"
    effect    = "Allow"
    actions   = ["ecs:DescribeTasks", "ecs:StopTask", "ecs:TagResource"]
    resources = [local.runner_task_arns]
  }

  statement {
    sid       = "PassTheRunnerExecutionRole"
    effect    = "Allow"
    actions   = ["iam:PassRole"]
    resources = [aws_iam_role.runner_execution.arn]

    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = [local.ecs_tasks_principal]
    }
  }

  # The core reads why AWS denied a call of a failed job: the details of an authorization ID
  # and an encoded authorization failure message. Neither action has a resource type. The
  # documents of the policies (iam:GetRequestAuthorizationPolicy) stay out of reach.
  statement {
    sid       = "ReadTheReasonsOfDenials"
    effect    = "Allow"
    actions   = ["iam:GetRequestAuthorizationDetails", "sts:DecodeAuthorizationMessage"]
    resources = ["*"]
  }

  # Before an approval the core asks the IAM simulator whether the applier role of a layer
  # may make the calls of the apply of a plan. Only the appliers of this environment.
  statement {
    sid       = "RehearseTheAppliesOfThisEnvironment"
    effect    = "Allow"
    actions   = ["iam:SimulatePrincipalPolicy"]
    resources = local.applier_role_arns
  }

  # The simulator takes only the resources of the Service Authorization Reference. For a call
  # that AWS checks on another resource, such as a path ARN of EKS, the rehearsal reads the
  # scope policies of this environment and evaluates them on that resource itself.
  statement {
    sid       = "ReadTheScopeOfThisEnvironment"
    effect    = "Allow"
    actions   = ["iam:GetPolicy", "iam:GetPolicyVersion"]
    resources = local.scope_policy_arns
  }

  # After each apply the core reads the calls of the session of its grant from the event
  # history of CloudTrail, and records each action that the permission table does not list.
  # LookupEvents has no resource type, so it cannot be limited to the sessions of the
  # appliers: it reads the management events of the account in each region.
  statement {
    sid       = "ReadTheCallsOfTheApplies"
    effect    = "Allow"
    actions   = ["cloudtrail:LookupEvents"]
    resources = ["*"]
  }

  # The core writes the inputs of the host packs, such as a licence that a person gives after
  # the install, and removes them with the pack (docs/PACKS.md E.6 and E.12). It reads none.
  statement {
    sid       = "WriteTheInputsOfTheHosts"
    effect    = "Allow"
    actions   = ["ssm:PutParameter", "ssm:DeleteParameter"]
    resources = [local.host_inputs_arn]
  }

  statement {
    sid       = "EncryptTheInputsOfTheHosts"
    effect    = "Allow"
    actions   = ["kms:Encrypt", "kms:GenerateDataKey"]
    resources = [aws_kms_key.settings.arn]

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = [local.ssm_service]
    }
  }

  # The core writes the three settings of the Slack app that an admin connects on the
  # dashboard, and no other setting (internal/ownsettings). It clears a setting by writing
  # the placeholder back, so it needs no right to delete them.
  statement {
    sid       = "WriteItsOwnSettings"
    effect    = "Allow"
    actions   = ["ssm:PutParameter"]
    resources = local.written_setting_arns
  }

  statement {
    sid       = "EncryptItsOwnSettings"
    effect    = "Allow"
    actions   = ["kms:Encrypt", "kms:GenerateDataKey"]
    resources = [aws_kms_key.settings.arn]

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = [local.ssm_service]
    }

    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:PARAMETER_ARN"
      values   = local.written_setting_arns
    }
  }

  # Converse needs bedrock:InvokeModel; the stream of an answer needs the second action.
  dynamic "statement" {
    for_each = var.bedrock_models == null ? [] : ["bedrock"]

    content {
      sid       = "InvokeTheModels"
      effect    = "Allow"
      actions   = ["bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream"]
      resources = local.bedrock_resources
    }
  }
}

resource "aws_iam_role_policy" "core" {
  name   = "core"
  role   = aws_iam_role.core.id
  policy = data.aws_iam_policy_document.core.json
}

resource "aws_iam_role" "runner_execution" {
  name               = "${local.name}-runner-execution"
  description        = "ECS pulls the runner image of S.R.C. ${var.env_name} and sends its logs"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_trust.json
}

data "aws_iam_policy_document" "runner_execution" {
  statement {
    sid       = "SignInToTheRegistry"
    effect    = "Allow"
    actions   = ["ecr:GetAuthorizationToken"]
    resources = ["*"]
  }

  statement {
    sid    = "PullTheRunnerImage"
    effect = "Allow"
    actions = [
      "ecr:BatchCheckLayerAvailability",
      "ecr:BatchGetImage",
      "ecr:GetDownloadUrlForLayer",
    ]
    resources = [aws_ecr_repository.runner.arn]
  }

  statement {
    sid       = "WriteTheRunnerLogs"
    effect    = "Allow"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = [local.runner_logs_arn]
  }
}

resource "aws_iam_role_policy" "runner_execution" {
  name   = "runner-execution"
  role   = aws_iam_role.runner_execution.id
  policy = data.aws_iam_policy_document.runner_execution.json
}

resource "aws_iam_role" "keycloak_execution" {
  name               = "${local.name}-keycloak-execution"
  description        = "ECS gives Keycloak of S.R.C. ${var.env_name} its secrets and sends its logs"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_trust.json
}

data "aws_iam_policy_document" "keycloak_execution" {
  statement {
    sid       = "ReadTheSettingsOfKeycloak"
    effect    = "Allow"
    actions   = ["ssm:GetParameters"]
    resources = ["${local.parameter_arn}${local.idp_parameter_path}/*"]
  }

  statement {
    sid       = "DecryptTheSettingsOfKeycloak"
    effect    = "Allow"
    actions   = ["kms:Decrypt"]
    resources = [aws_kms_key.settings.arn]
  }

  statement {
    sid       = "WriteTheKeycloakLogs"
    effect    = "Allow"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = [local.keycloak_logs_arn]
  }
}

resource "aws_iam_role_policy" "keycloak_execution" {
  name   = "keycloak-execution"
  role   = aws_iam_role.keycloak_execution.id
  policy = data.aws_iam_policy_document.keycloak_execution.json
}
