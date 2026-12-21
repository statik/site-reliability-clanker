# The settings of the core are SecureString parameters below one path, encrypted with a
# customer key. CLANKER_PARAMETER_PATH in the image of the core names the path.
#
# The core reads only the parameters directly below the path (internal/awsparams), and each
# of them must be a setting of the core. The settings of Keycloak are one level deeper.
# The permission boundary of the agent roles denies the reading of /src and of every
# parameter below it.

locals {
  parameter_path     = "/src/${var.env_name}"
  idp_parameter_path = "${local.parameter_path}/idp"
  parameter_arn      = "arn:${local.partition}:ssm:${local.arn_suffix}:parameter"
  ssm_service        = "ssm.${var.region}.amazonaws.com"

  # The inputs of the host packs, such as a licence, which the core writes and the instance
  # role of each host reads (docs/PACKS.md E.6): /clanker-host/<env>/<pack>/inputs/<key>.
  host_inputs_arn = "${local.parameter_arn}/clanker-host/${var.env_name}/*/inputs/*"
  # The settings that the core writes itself (internal/ownsettings): the Slack app that an
  # admin connects on the dashboard. A parameter cannot be empty, so the stack makes each
  # with the placeholder, which the core reads as no setting.
  written_setting_names = [
    "CLANKER_SLACK_APP_TOKEN", "CLANKER_SLACK_BOT_TOKEN", "CLANKER_SLACK_CHANNEL",
  ]
  written_setting_placeholder = "not set: the core writes this setting"
  written_setting_arns = [
    for name in local.written_setting_names :
    "${local.parameter_arn}${local.parameter_path}/${name}"
  ]

  # The instance roles of the hosts, which 40-platform makes below the path of the workload
  # roles of 00-bootstrap.
  host_role_arns = format("arn:%s:iam::%s:role/clanker-workload/%s/clanker-%s-*-host",
  local.partition, local.account_id, var.env_name, var.env_name)
}

resource "random_password" "client_secret" {
  length  = 40
  special = false
}

resource "random_password" "user" {
  for_each = toset(["admin", "approver"])

  length  = 24
  special = false
}

resource "tls_private_key" "signing" {
  algorithm = "ED25519"
}

locals {
  # The core reads its signing key as a Go ed25519.PrivateKey in base64: the 32-byte seed,
  # then the 32-byte public key. A PKCS #8 Ed25519 key is a 16-byte header and the seed. A
  # SubjectPublicKeyInfo is a 12-byte header and the public key. OpenTofu has no byte type,
  # so the bytes pass through ISO-8859-1 text, which has one character for each byte.
  signing_der = {
    for part, pem in {
      private = tls_private_key.signing.private_key_pem_pkcs8
      public  = tls_private_key.signing.public_key_pem
    } : part => textdecodebase64(replace(pem, "/-----[^-]+-----|\\s/", ""), "ISO-8859-1")
  }
  signing_der_headers = {
    private = textencodebase64(regex("(?s)^(.{16})", local.signing_der.private)[0], "ISO-8859-1")
    public  = textencodebase64(regex("(?s)^(.{12})", local.signing_der.public)[0], "ISO-8859-1")
  }
  signing_key = textencodebase64(join("", [
    regex("(?s)^.{16}(.{32})$", local.signing_der.private)[0],
    regex("(?s)^.{12}(.{32})$", local.signing_der.public)[0],
  ]), "ISO-8859-1")
}

locals {
  admin_email    = "admin@${local.idp_host}"
  approver_email = "approver@${local.idp_host}"

  # The settings of the model on Bedrock. The region of Bedrock is AWS_REGION of the image.
  model_settings = var.bedrock_models == null ? {} : merge(
    { CLANKER_LLM_PROVIDER = "bedrock" },
    { for role, model in var.bedrock_models : "CLANKER_LLM_MODEL_${upper(role)}" => model },
  )

  # The packs that take the licence key of Connect, each in its own setting.
  connect_license_settings = [
    "CLANKER_PACK_CONNECT_LICENSE_KEY", "CLANKER_PACK_CONNECT_VM_LICENSE_KEY",
  ]

  # CLANKER_APPROVER_EMAILS makes the second user of Keycloak an approver. A T3 change
  # needs that person when t3_approvers is 2; with 1 the person can approve but need not.
  core_settings = merge(local.model_settings, {
    for name in local.connect_license_settings : name => var.connect_license_key
    }, {
    CLANKER_DATABASE_URL        = local.database_url
    CLANKER_SIGNING_KEY         = local.signing_key
    CLANKER_PUBLIC_URL          = local.core_url
    CLANKER_OIDC_ISSUER         = local.oidc_issuer
    CLANKER_OIDC_CLIENT_ID      = local.client_id
    CLANKER_OIDC_CLIENT_SECRET  = random_password.client_secret.result
    CLANKER_ADMIN_EMAIL         = local.admin_email
    CLANKER_APPROVER_EMAILS     = local.approver_email
    CLANKER_AWS_RUNNER          = local.runner_setting
    CLANKER_AWS_LAYER_VARIABLES = local.layer_variables
    OPENROUTER_API_KEY          = var.model_api_key
    CLANKER_T3_APPROVERS        = tostring(var.t3_approvers)
  })
  # A for_each key cannot come from a map with secret values, so the names are a list.
  core_setting_names = toset(concat(
    keys(local.model_settings),
    [
      "CLANKER_DATABASE_URL", "CLANKER_SIGNING_KEY", "CLANKER_PUBLIC_URL", "CLANKER_OIDC_ISSUER",
      "CLANKER_OIDC_CLIENT_ID", "CLANKER_OIDC_CLIENT_SECRET", "CLANKER_ADMIN_EMAIL",
      "CLANKER_APPROVER_EMAILS", "CLANKER_AWS_LAYER_VARIABLES",
    ],
    var.runner_image_digest == null ? [] : ["CLANKER_AWS_RUNNER"],
    nonsensitive(var.model_api_key == null) ? [] : ["OPENROUTER_API_KEY"],
    nonsensitive(var.connect_license_key == null) ? [] : local.connect_license_settings,
    var.t3_approvers == null ? [] : ["CLANKER_T3_APPROVERS"],
  ))

  # CLANKER_AWS_LAYER_VARIABLES: the inputs of layers 10 to 50 that belong to this account.
  # The core gives each one to the jobs of the layers as TF_VAR_<name>. The operator is the
  # role of the person who applies this stack, without the session. dns_zone_id and
  # app_domain are for the record *.<app_domain> of 40-platform, the host names of the packs:
  # app_domain is the name of the dashboard. The two cluster_api_* inputs are for the
  # private API server of 20-cluster: the paths of people into the network that the load
  # balancer admits, and the groups of the core and of its runners.
  layer_variables = jsonencode({
    existing_network_id         = var.vpc_id
    existing_private_subnet_ids = var.private_subnet_ids
    image_registry              = local.image_registry
    required_tags               = var.required_tags
    operator_principal_arn      = data.aws_iam_session_context.operator.issuer_arn
    dns_zone_id                 = var.zone_id
    app_domain                  = lower(local.core_host)
    cluster_api_cidrs           = var.access_cidrs
    cluster_api_security_group_ids = compact([aws_security_group.core.id,
    aws_security_group.runner.id, var.router_security_group_id])
  })

  idp_settings = {
    CLANKER_OIDC_CLIENT_SECRET = random_password.client_secret.result
    REALM_ADMIN_PASSWORD       = random_password.user["admin"].result
    REALM_APPROVER_PASSWORD    = random_password.user["approver"].result
  }
  idp_setting_names = toset(["CLANKER_OIDC_CLIENT_SECRET", "REALM_ADMIN_PASSWORD",
  "REALM_APPROVER_PASSWORD"])
}

data "aws_iam_policy_document" "settings_key" {
  # The account manages the key, so that the key never becomes unmanageable. No statement
  # lets an IAM policy use the key: applier-30-data has kms:Decrypt on every key.
  statement {
    sid    = "AccountManagesTheKey"
    effect = "Allow"
    actions = [
      "kms:CancelKeyDeletion",
      "kms:CreateAlias",
      "kms:DeleteAlias",
      "kms:DescribeKey",
      "kms:DisableKey",
      "kms:DisableKeyRotation",
      "kms:EnableKey",
      "kms:EnableKeyRotation",
      "kms:GetKeyPolicy",
      "kms:GetKeyRotationStatus",
      "kms:ListAliases",
      "kms:ListKeyPolicies",
      "kms:ListResourceTags",
      "kms:PutKeyPolicy",
      "kms:ScheduleKeyDeletion",
      "kms:TagResource",
      "kms:UntagResource",
      "kms:UpdateAlias",
      "kms:UpdateKeyDescription",
    ]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = ["arn:${local.partition}:iam::${local.account_id}:root"]
    }
  }

  # The role that applies this stack writes the parameters, and the provider reads each one
  # back with decryption.
  statement {
    sid       = "OperatorWritesTheSettings"
    effect    = "Allow"
    actions   = ["kms:Decrypt", "kms:Encrypt"]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = [data.aws_iam_session_context.operator.issuer_arn]
    }

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = [local.ssm_service]
    }
  }

  statement {
    sid       = "CoreReadsItsSettings"
    effect    = "Allow"
    actions   = ["kms:Decrypt"]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = [aws_iam_role.core.arn]
    }

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = [local.ssm_service]
    }

    condition {
      test     = "StringLike"
      variable = "kms:EncryptionContext:PARAMETER_ARN"
      values   = ["${local.parameter_arn}${local.parameter_path}/*"]
    }
  }

  # The core writes the inputs of the host packs with the key, and reads none of them.
  statement {
    sid       = "CoreWritesTheInputsOfTheHosts"
    effect    = "Allow"
    actions   = ["kms:Encrypt", "kms:GenerateDataKey"]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = [aws_iam_role.core.arn]
    }

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = [local.ssm_service]
    }

    condition {
      test     = "StringLike"
      variable = "kms:EncryptionContext:PARAMETER_ARN"
      values   = [local.host_inputs_arn]
    }
  }

  # The core encrypts with the key the three settings that it writes itself, and no other
  # parameter but the inputs of the hosts. It reads them with its other settings.
  statement {
    sid       = "CoreWritesItsOwnSettings"
    effect    = "Allow"
    actions   = ["kms:Encrypt", "kms:GenerateDataKey"]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = [aws_iam_role.core.arn]
    }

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

  # The instance role of a host decrypts the inputs of the host packs through Systems
  # Manager, and nothing else of the key. The roles do not exist when this stack is applied,
  # so the statement names them by the pattern of their ARN; the policy of each role lets it
  # read only the parameters of its own pack.
  statement {
    sid       = "HostsReadTheirInputs"
    effect    = "Allow"
    actions   = ["kms:Decrypt"]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = ["*"]
    }

    condition {
      test     = "ArnLike"
      variable = "aws:PrincipalArn"
      values   = [local.host_role_arns]
    }

    condition {
      test     = "StringEquals"
      variable = "kms:CallerAccount"
      values   = [local.account_id]
    }

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = [local.ssm_service]
    }

    condition {
      test     = "StringLike"
      variable = "kms:EncryptionContext:PARAMETER_ARN"
      values   = [local.host_inputs_arn]
    }
  }

  statement {
    sid       = "KeycloakReadsItsOwnSettings"
    effect    = "Allow"
    actions   = ["kms:Decrypt"]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = [aws_iam_role.keycloak_execution.arn]
    }

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = [local.ssm_service]
    }

    condition {
      test     = "StringLike"
      variable = "kms:EncryptionContext:PARAMETER_ARN"
      values   = ["${local.parameter_arn}${local.idp_parameter_path}/*"]
    }
  }
}

resource "aws_kms_key" "settings" {
  description             = "Settings of the S.R.C. core ${var.env_name} in Parameter Store"
  deletion_window_in_days = 7
  enable_key_rotation     = true
  policy                  = data.aws_iam_policy_document.settings_key.json
}

resource "aws_kms_alias" "settings" {
  name          = "alias/${local.name}-settings"
  target_key_id = aws_kms_key.settings.key_id
}

resource "aws_ssm_parameter" "core" {
  for_each = local.core_setting_names

  name   = "${local.parameter_path}/${each.key}"
  type   = "SecureString"
  key_id = aws_kms_key.settings.arn
  value  = local.core_settings[each.key]

  lifecycle {
    precondition {
      condition = each.key != "CLANKER_SIGNING_KEY" || (
        local.signing_der_headers.private == "MC4CAQAwBQYDK2VwBCIEIA==" &&
        local.signing_der_headers.public == "MCowBQYDK2VwAyEA"
      )
      error_message = "The Ed25519 key is not in the PKCS #8 and SPKI layout of signing_key."
    }
  }
}

# The slot of the outputs of 00-bootstrap. `clanker bootstrap --cloud aws --kms-key <this
# key>` overwrites it as a SecureString. Until then the value is a placeholder that stops the
# start of the core, so apply phase 2 after the outputs are written.
resource "aws_ssm_parameter" "bootstrap" {
  name   = "${local.parameter_path}/CLANKER_AWS_BOOTSTRAP"
  type   = "SecureString"
  key_id = aws_kms_key.settings.arn
  value  = "not written: put the outputs of 00-bootstrap here"

  lifecycle {
    ignore_changes = [value]
  }
}

# The slots of the settings that the core writes itself. The stack ignores later values,
# so an apply keeps what the core wrote. The core clears a setting by writing the
# placeholder back.
resource "aws_ssm_parameter" "written" {
  for_each = toset(local.written_setting_names)

  name   = "${local.parameter_path}/${each.key}"
  type   = "SecureString"
  key_id = aws_kms_key.settings.arn
  value  = local.written_setting_placeholder

  lifecycle {
    ignore_changes = [value]
  }
}

resource "aws_ssm_parameter" "idp" {
  for_each = local.idp_setting_names

  name   = "${local.idp_parameter_path}/${each.key}"
  type   = "SecureString"
  key_id = aws_kms_key.settings.arn
  value  = local.idp_settings[each.key]
}
