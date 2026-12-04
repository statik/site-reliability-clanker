# The service accounts of the home. The core runs as clanker-<env>-core, the broker principal
# of 00-bootstrap. Keycloak runs as clanker-<env>-core-idp. Neither has a key.

resource "google_service_account" "core" {
  account_id   = local.name
  display_name = "S.R.C. core ${var.env_name}"
  description  = "The core of the control plane of the environment ${var.env_name}."

  depends_on = [google_project_service.home]
}

resource "google_service_account" "keycloak" {
  account_id   = "${local.name}-idp"
  display_name = "S.R.C. Keycloak ${var.env_name}"
  description  = "Keycloak, the identity provider of the core of the environment ${var.env_name}."

  depends_on = [google_project_service.home]
}

# The core lists the secrets of its environment with the filter name:clanker-<env>-
# (internal/gcpsecrets). Secret Manager checks secretmanager.secrets.list on the project, so
# the role is on the project. It shows the names and the metadata of the secrets, never a
# value: each value needs the binding on its own secret in settings.tf.
resource "google_project_iam_member" "core_lists_secrets" {
  project = var.project_id
  role    = "roles/secretmanager.viewer"
  member  = google_service_account.core.member
}

# Container-Optimized OS ships the output of the containers to Cloud Logging as the account of the
# VM (google-logging-enabled in keycloak.tf). The role writes entries and nothing else. COS
# starts its logging agent without a metric writer, so roles/monitoring.metricWriter is not
# granted.
resource "google_project_iam_member" "keycloak_writes_logs" {
  project = var.project_id
  role    = "roles/logging.logWriter"
  member  = google_service_account.keycloak.member
}
