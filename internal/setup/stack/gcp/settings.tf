# The settings of the core are secrets of Secret Manager, one for each setting, with the ID
# clanker-<env>-<NAME>: the core lists the secrets with the filter name:clanker-<env>- and
# reads each one whose rest is a setting name (internal/gcpsecrets). The settings of Keycloak
# are the secrets clanker-<env>-core-idp-<NAME>, whose rest is not a setting name, so the
# core reads none of them. Each secret has one accessor: the core, or Keycloak.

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
  # so the bytes pass through ISO-8859-1 text, which has one character for each byte. The
  # home stack on AWS makes the key in the same way.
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

  # CLANKER_RELAY_ADDR and CLANKER_RELAY_TARGET turn on the relay port of the core, which
  # forwards each connection of the IAP tunnel to the load balancer, and to nothing else.
  # CLANKER_GCP_RUNNER names the runner jobs of phase 2 (runner.tf). The agent roles call
  # Gemini on Vertex AI in the project at the global endpoint, with the token of the service
  # account of the core (iam.tf). A role without a model setting gets the default model of
  # the core.
  model_settings = {
    for role, model in var.vertex_models : "CLANKER_LLM_MODEL_${upper(role)}" => model
  }
  core_settings = merge(local.model_settings, {
    CLANKER_LLM_PROVIDER       = "vertex"
    CLANKER_LLM_PROJECT        = var.project_id
    CLANKER_LLM_REGION         = "global"
    CLANKER_DATABASE_URL       = local.database_url
    CLANKER_SIGNING_KEY        = local.signing_key
    CLANKER_PUBLIC_URL         = local.core_url
    CLANKER_OIDC_ISSUER        = local.oidc_issuer
    CLANKER_OIDC_CLIENT_ID     = local.client_id
    CLANKER_OIDC_CLIENT_SECRET = random_password.client_secret.result
    CLANKER_ADMIN_EMAIL        = local.admin_email
    CLANKER_APPROVER_EMAILS    = local.approver_email
    CLANKER_RELAY_ADDR         = "0.0.0.0:${local.relay_port}"
    CLANKER_RELAY_TARGET       = "${google_compute_address.load_balancer.address}:443"
    CLANKER_T3_APPROVERS       = tostring(var.t3_approvers)
    CLANKER_GCP_RUNNER         = local.runner_setting
  })
  # A for_each key cannot come from a map with secret values, so the names are a list.
  core_setting_names = toset(concat(
    [
      "CLANKER_DATABASE_URL", "CLANKER_SIGNING_KEY", "CLANKER_PUBLIC_URL", "CLANKER_OIDC_ISSUER",
      "CLANKER_OIDC_CLIENT_ID", "CLANKER_OIDC_CLIENT_SECRET", "CLANKER_ADMIN_EMAIL",
      "CLANKER_APPROVER_EMAILS", "CLANKER_RELAY_ADDR", "CLANKER_RELAY_TARGET",
      "CLANKER_LLM_PROVIDER", "CLANKER_LLM_PROJECT", "CLANKER_LLM_REGION",
    ],
    keys(local.model_settings),
    var.t3_approvers == null ? [] : ["CLANKER_T3_APPROVERS"],
    var.runner_image_digest == null ? [] : ["CLANKER_GCP_RUNNER"],
  ))

  # The settings that the core writes itself (internal/ownsettings): the Slack app that an
  # admin connects on the dashboard. Their secrets have no version in this stack.
  written_setting_names = [
    "CLANKER_SLACK_APP_TOKEN", "CLANKER_SLACK_BOT_TOKEN", "CLANKER_SLACK_CHANNEL",
  ]

  idp_settings = {
    CLANKER_OIDC_CLIENT_SECRET = random_password.client_secret.result
    REALM_ADMIN_PASSWORD       = random_password.user["admin"].result
    REALM_APPROVER_PASSWORD    = random_password.user["approver"].result
  }
  idp_setting_names = toset(["CLANKER_OIDC_CLIENT_SECRET", "REALM_ADMIN_PASSWORD",
  "REALM_APPROVER_PASSWORD"])
}

# The replicas stay in the region of the environment, which an organization policy on the
# locations of resources allows when it allows the region.
resource "google_secret_manager_secret" "core" {
  for_each = local.core_setting_names

  secret_id = "clanker-${var.env_name}-${each.key}"

  replication {
    user_managed {
      replicas {
        location = var.region
      }
    }
  }

  depends_on = [google_project_service.home]
}

resource "google_secret_manager_secret_version" "core" {
  for_each = local.core_setting_names

  secret      = google_secret_manager_secret.core[each.key].id
  secret_data = local.core_settings[each.key]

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

resource "google_secret_manager_secret_iam_member" "core" {
  for_each = local.core_setting_names

  secret_id = google_secret_manager_secret.core[each.key].id
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.core.member
}

# The secret of CLANKER_GCP_BOOTSTRAP, the outputs of layer 00-bootstrap, has no version in
# this stack. The bootstrap of the layers adds a version with the sign-in of the person (the
# installer, or `clanker bootstrap --cloud gcp`), and the destroy of the layers destroys the
# versions, so the person needs no right to make a secret. The core reads it with its other
# settings, and starts without the setting while the secret has no enabled version.
resource "google_secret_manager_secret" "bootstrap" {
  secret_id = "clanker-${var.env_name}-CLANKER_GCP_BOOTSTRAP"

  replication {
    user_managed {
      replicas {
        location = var.region
      }
    }
  }

  depends_on = [google_project_service.home]
}

resource "google_secret_manager_secret_iam_member" "bootstrap" {
  secret_id = google_secret_manager_secret.bootstrap.id
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.core.member
}

# The secrets of the settings that the core writes itself. The core adds a version for a new
# value, and clears a setting by destroying its versions. It starts without a setting whose
# secret has no enabled version, as for CLANKER_GCP_BOOTSTRAP.
resource "google_secret_manager_secret" "written" {
  for_each = toset(local.written_setting_names)

  secret_id = "clanker-${var.env_name}-${each.key}"

  replication {
    user_managed {
      replicas {
        location = var.region
      }
    }
  }

  depends_on = [google_project_service.home]
}

resource "google_secret_manager_secret_iam_member" "written_read" {
  for_each = toset(local.written_setting_names)

  secret_id = google_secret_manager_secret.written[each.key].id
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.core.member
}

resource "google_secret_manager_secret_iam_member" "written_write" {
  for_each = toset(local.written_setting_names)

  secret_id = google_secret_manager_secret.written[each.key].id
  role      = google_project_iam_custom_role.core_settings.name
  member    = google_service_account.core.member
}

resource "google_secret_manager_secret" "idp" {
  for_each = local.idp_setting_names

  secret_id = "${local.name}-idp-${each.key}"

  replication {
    user_managed {
      replicas {
        location = var.region
      }
    }
  }

  depends_on = [google_project_service.home]
}

resource "google_secret_manager_secret_version" "idp" {
  for_each = local.idp_setting_names

  secret      = google_secret_manager_secret.idp[each.key].id
  secret_data = local.idp_settings[each.key]
}

resource "google_secret_manager_secret_iam_member" "idp" {
  for_each = local.idp_setting_names

  secret_id = google_secret_manager_secret.idp[each.key].id
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.keycloak.member
}
