# Keycloak is the identity provider of the core: one instance of a Cloud Run service behind
# the load balancer, with the realm of the input keycloak_realm and its users in a file
# database of the instance (--db=dev-file), as on AWS. It needs no database of Cloud SQL and
# no path into the network. S.R.C. does not manage it.

locals {
  # The digest of the home stack on AWS: an image index with linux/amd64, which Cloud Run
  # runs, and linux/arm64, which Fargate runs. internal/setup/stack tests that both stacks pin
  # the same digest.
  keycloak_digest = "sha256:7e66a96e4739239070aeaf72e4c5decf0f7f682cfc725b9f7ea2b336eaba38b3"
  keycloak_image = format("%s/%s/%s/keycloak/keycloak@%s", local.registry_host, var.project_id,
  google_artifact_registry_repository.quay.repository_id, local.keycloak_digest)

  realm       = jsondecode(var.keycloak_realm)
  realm_name  = local.realm.realm
  client_id   = local.realm.clients[0].clientId
  oidc_issuer = "${local.idp_url}/realms/${local.realm_name}"
  discovery   = "/realms/${local.realm_name}/.well-known/openid-configuration"

  # Keycloak replaces ${NAME} in the realm with the variable NAME when it imports the realm,
  # and keeps the text ${NAME} when the variable is not set.
  realm_variables = sort(distinct([
    for match in regexall("\\$\\{([A-Za-z_][A-Za-z0-9_]*)\\}", var.keycloak_realm) : match[0]
  ]))
  realm_values = {
    CLANKER_PUBLIC_URL   = local.core_url
    CLANKER_ADMIN_EMAIL  = local.admin_email
    REALM_APPROVER_EMAIL = local.approver_email
  }
  realm_variables_given = setunion(
    [for name, value in local.realm_values : name if value != ""],
    local.idp_setting_names,
  )
  realm_variables_missing = join(", ", sort(setsubtract(
    local.realm_variables, local.realm_variables_given,
  )))

  keycloak_start = file("${path.module}/keycloak-start.sh")

  keycloak_environment = merge(local.realm_values, {
    KC_DB            = "dev-file"
    KC_HOSTNAME      = local.idp_url
    KC_HTTP_ENABLED  = "true"
    KC_PROXY_HEADERS = "xforwarded"
    REALM_JSON       = var.keycloak_realm
  })
}

# Only the load balancer reaches the service, so it needs no invoker binding: no binding for
# allUsers, which an organization policy on the members of policies can refuse. One instance
# at a time, because each instance has its own file database; it bills its CPU only while it
# serves a request. The apply waits until the startup probe gets the discovery document.
resource "google_cloud_run_v2_service" "keycloak" {
  name                 = "${local.name}-idp"
  location             = var.region
  ingress              = "INGRESS_TRAFFIC_INTERNAL_LOAD_BALANCER"
  invoker_iam_disabled = true
  deletion_protection  = false

  template {
    service_account                  = google_service_account.keycloak.email
    max_instance_request_concurrency = 80
    timeout                          = "300s"

    scaling {
      min_instance_count = 1
      max_instance_count = 1
    }

    containers {
      image = local.keycloak_image
      # keycloak-start.sh stops the container when a variable of the realm is missing, and
      # then starts Keycloak in production mode with the realm.
      command = ["/bin/bash", "-c"]
      args    = concat([local.keycloak_start, "keycloak-start"], local.realm_variables)

      ports {
        container_port = local.keycloak_port
      }

      resources {
        limits            = { cpu = "1", memory = "2Gi" }
        cpu_idle          = true
        startup_cpu_boost = true
      }

      dynamic "env" {
        for_each = local.keycloak_environment

        content {
          name  = env.key
          value = env.value
        }
      }

      dynamic "env" {
        for_each = local.idp_setting_names

        content {
          name = env.key

          value_source {
            secret_key_ref {
              secret  = google_secret_manager_secret.idp[env.key].secret_id
              version = google_secret_manager_secret_version.idp[env.key].version
            }
          }
        }
      }

      startup_probe {
        initial_delay_seconds = 10
        period_seconds        = 10
        timeout_seconds       = 5
        failure_threshold     = 30

        http_get {
          path = local.discovery
          port = local.keycloak_port
        }
      }
    }
  }

  lifecycle {
    precondition {
      condition     = local.realm_variables_missing == ""
      error_message = "Keycloak lacks these realm variables: ${local.realm_variables_missing}."
    }
  }

  depends_on = [google_secret_manager_secret_iam_member.idp]
}
