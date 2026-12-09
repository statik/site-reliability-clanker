data "aws_caller_identity" "current" {}

data "aws_partition" "current" {}

locals {
  account_id  = data.aws_caller_identity.current.account_id
  partition   = data.aws_partition.current.partition
  name_prefix = "clanker-${var.env_name}"

  # The roles that 20-cluster creates are below a path of their own environment, so the
  # appliers of one environment cannot change the roles of another.
  agent_role_path    = "/clanker/"
  workload_role_path = "/clanker-workload/${var.env_name}/"
  iam_arn_prefix     = "arn:${local.partition}:iam::${local.account_id}"

  boundary_name = "${local.name_prefix}-boundary"
  boundary_arn  = "${local.iam_arn_prefix}:policy/${local.boundary_name}"

  # The two policies that keep each agent role inside its environment (scope.tf).
  scope_policy_names = {
    names = "${local.name_prefix}-scope"
    tags  = "${local.name_prefix}-scope-tags"
    hosts = "${local.name_prefix}-scope-hosts"
  }
  scope_policy_arns = [
    for name in values(local.scope_policy_names) : "${local.iam_arn_prefix}:policy/${name}"
  ]

  # The policy that keeps the roles of 20-cluster to the cluster of this environment
  # (scope_workload.tf). 20-cluster attaches it by this name.
  workload_scope_name = "${local.name_prefix}-scope-workload"
  workload_scope_arn  = "${local.iam_arn_prefix}:policy/${local.workload_scope_name}"

  standing_roles = toset(["observer", "planner"])

  applier_roles = { for layer in var.applier_layers : "applier-${layer}" => layer }

  # Roles with no standing use. The value is the layer that the session must name, or "" when
  # the role is not tied to a layer. On Kubernetes the sessions of the runbook role only sign
  # the tokens of the cluster; its IAM policy is for the hosts that a layer makes.
  gated_roles = merge(local.applier_roles, { debugger = "", runbook = "" })
}

data "aws_iam_policy_document" "trust_standing" {
  statement {
    sid     = "BrokerOnly"
    effect  = "Allow"
    actions = ["sts:AssumeRole", "sts:TagSession"]

    principals {
      type        = "AWS"
      identifiers = [var.broker_principal]
    }
  }
}

data "aws_iam_policy_document" "trust_gated" {
  for_each = local.gated_roles

  statement {
    sid     = "BrokerOnlyWithGrant"
    effect  = "Allow"
    actions = ["sts:AssumeRole", "sts:TagSession"]

    principals {
      type        = "AWS"
      identifiers = [var.broker_principal]
    }

    condition {
      test     = "StringLike"
      variable = "aws:RequestTag/clanker_grant"
      values   = ["?*"]
    }

    condition {
      test     = "StringEquals"
      variable = "aws:RequestTag/clanker_env"
      values   = [var.env_name]
    }

    dynamic "condition" {
      for_each = each.value == "" ? [] : [each.value]

      content {
        test     = "StringEquals"
        variable = "aws:RequestTag/clanker_layer"
        values   = [condition.value]
      }
    }
  }
}

resource "aws_iam_role" "standing" {
  for_each = local.standing_roles

  name                 = "${local.name_prefix}-${each.key}"
  path                 = local.agent_role_path
  assume_role_policy   = data.aws_iam_policy_document.trust_standing.json
  permissions_boundary = aws_iam_policy.boundary.arn
  max_session_duration = 3600
}

resource "aws_iam_role" "gated" {
  for_each = local.gated_roles

  name                 = "${local.name_prefix}-${each.key}"
  path                 = local.agent_role_path
  assume_role_policy   = data.aws_iam_policy_document.trust_gated[each.key].json
  permissions_boundary = aws_iam_policy.boundary.arn
  max_session_duration = 3600
}

resource "aws_iam_role_policy_attachment" "observer" {
  for_each = toset(["job-function/ViewOnlyAccess", "CloudWatchReadOnlyAccess"])

  role       = aws_iam_role.standing["observer"].name
  policy_arn = "arn:${local.partition}:iam::aws:policy/${each.key}"
}

resource "aws_iam_role_policy" "observer" {
  name   = "inventory"
  role   = aws_iam_role.standing["observer"].id
  policy = data.aws_iam_policy_document.observer.json
}

# The planner has no managed policy: the inline policy names each read that a plan needs.
resource "aws_iam_role_policy" "planner" {
  name   = "plan"
  role   = aws_iam_role.standing["planner"].id
  policy = data.aws_iam_policy_document.planner.json
}

resource "aws_iam_role_policy" "debugger" {
  name   = "cluster-login"
  role   = aws_iam_role.gated["debugger"].id
  policy = data.aws_iam_policy_document.debugger.json
}

resource "aws_iam_role_policy" "runbook" {
  name   = "hosts"
  role   = aws_iam_role.gated["runbook"].id
  policy = data.aws_iam_policy_document.runbook.json
}

resource "aws_iam_role_policy" "applier" {
  for_each = local.applier_roles

  name   = "apply-${each.value}"
  role   = aws_iam_role.gated[each.key].id
  policy = data.aws_iam_policy_document.applier[each.value].json
}

# Every agent role gets the three scope policies. The roles that 20-cluster creates for EKS,
# the nodes and the EFS CSI driver get the boundary and clanker-<env>-scope-workload, which
# 20-cluster attaches: see scope.tf and scope_workload.tf.
resource "aws_iam_role_policy_attachment" "scope" {
  for_each = {
    for pair in setproduct(
      concat(tolist(local.standing_roles), keys(local.gated_roles)), keys(local.scope_policy_names)
    ) : "${pair[0]}/${pair[1]}" => { role = pair[0], policy = pair[1] }
  }

  role = (
    contains(tolist(local.standing_roles), each.value.role)
    ? aws_iam_role.standing[each.value.role].name
    : aws_iam_role.gated[each.value.role].name
  )
  policy_arn = aws_iam_policy.scope[each.value.policy].arn
}
