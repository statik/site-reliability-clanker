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

# The core calls Gemini through the OpenAI-compatible route of Vertex AI,
# projects/<project>/locations/global/endpoints/openapi/chat/completions, which needs
# aiplatform.endpoints.predict on the endpoint:
# https://cloud.google.com/vertex-ai/docs/reference/rest/v1beta1/projects.locations.endpoints.chat/completions
# The route has no resource of its own to bind a role on, so the role is on the project. It
# holds that one permission and not the role Vertex AI User, which can also create and deploy
# models, endpoints and jobs that cost money. A deleted custom role keeps its ID for some
# days; the provider undeletes it when a new installation of the environment makes it again.
resource "google_project_iam_custom_role" "core_model" {
  project     = var.project_id
  role_id     = "clanker_${replace(var.env_name, "-", "_")}_core_model"
  title       = "S.R.C. core ${var.env_name} model"
  description = "Calls a Gemini model on Vertex AI: the agent roles of the core ${var.env_name}."
  permissions = ["aiplatform.endpoints.predict"]

  depends_on = [google_project_service.home]
}

resource "google_project_iam_member" "core_calls_model" {
  project = var.project_id
  role    = google_project_iam_custom_role.core_model.name
  member  = google_service_account.core.member
}

# The core adds a version to each secret of the settings that it writes itself, and lists
# and destroys the versions of one to clear it (internal/ownsettings). The role holds the
# permissions of these three calls, and settings.tf grants it on those three secrets only.
# The core lists versions through roles/secretmanager.viewer too; the role names the list
# again, so that it works alone.
# The role Secret Version Manager also enables, disables and reads the metadata of versions,
# and starts a rotation: https://docs.cloud.google.com/iam/docs/roles-permissions/secretmanager
# Custom roles take each of the three permissions:
# https://docs.cloud.google.com/iam/docs/custom-roles-permissions-support
resource "google_project_iam_custom_role" "core_settings" {
  project     = var.project_id
  role_id     = "clanker_${replace(var.env_name, "-", "_")}_core_settings"
  title       = "S.R.C. core ${var.env_name} settings"
  description = "Writes the versions of the settings of Slack of the core ${var.env_name}."
  permissions = [
    "secretmanager.versions.add", "secretmanager.versions.destroy", "secretmanager.versions.list",
  ]

  depends_on = [google_project_service.home]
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
