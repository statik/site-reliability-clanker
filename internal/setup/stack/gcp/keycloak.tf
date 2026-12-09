# Keycloak is the identity provider of the core: one small VM of Compute Engine behind the
# load balancer, with the realm of the input keycloak_realm and its users in a file database
# (--db=dev-file), as on AWS. The file database is on a persistent disk, so a restart of the
# VM keeps the users. It needs no database of Cloud SQL. S.R.C. does not manage it.
#
# The VM, and not Cloud Run: an organization that enforces run.managed.requireInvokerIam
# refuses a Cloud Run service without the invoker check, and with the check on, the browsers
# behind the internal load balancer carry no identity token. No organization policy on Cloud
# Run touches a VM that has no external address.

locals {
  # The digest of the home stack on AWS: an image index with linux/amd64, which the VM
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
    # The VM has 2 GB for the operating system, Docker and Keycloak: half of it is the heap.
    JAVA_OPTS_KC_HEAP = "-XX:MaxRAMPercentage=50 -XX:MinRAMPercentage=50"
  })

  # The VM reads each secret of Keycloak from Secret Manager when it starts: NAME=version.
  keycloak_secret_versions = [
    for name in sort(tolist(local.idp_setting_names)) :
    "${name}=projects/${var.project_id}/secrets/${google_secret_manager_secret.idp[name].secret_id}/versions/${google_secret_manager_secret_version.idp[name].version}"
  ]

  # The disk of the file database is the device google-keycloak-data of the VM.
  keycloak_data_device = "keycloak-data"
}

# The disk of the file database. A new VM that attaches it finds the users of the old one.
resource "google_compute_disk" "keycloak_data" {
  name   = "${local.name}-idp-data"
  zone   = local.zone
  type   = "pd-balanced"
  size   = 10
  labels = local.labels

  depends_on = [google_project_service.home]
}

# The VM has no external address, so only the load balancer reaches it (firewall in
# network.tf). It runs Container-Optimized OS as a Shielded VM, and OS Login is the only way
# to sign in to it: the stack opens no SSH port. keycloak-vm.sh starts the container at each
# boot, with the secrets that the account of Keycloak reads from Secret Manager. A change of
# the image, the realm or the variables reaches the VM at its next boot.
resource "google_compute_instance" "keycloak" {
  name                      = "${local.name}-idp"
  zone                      = local.zone
  machine_type              = "e2-small"
  labels                    = local.labels
  allow_stopping_for_update = true

  boot_disk {
    initialize_params {
      image  = "cos-cloud/cos-stable"
      size   = 10
      type   = "pd-balanced"
      labels = local.labels
    }
  }

  attached_disk {
    source      = google_compute_disk.keycloak_data.self_link
    device_name = local.keycloak_data_device
  }

  network_interface {
    subnetwork = data.google_compute_subnetwork.this.self_link
  }

  shielded_instance_config {
    enable_secure_boot          = true
    enable_vtpm                 = true
    enable_integrity_monitoring = true
  }

  service_account {
    email  = google_service_account.keycloak.email
    scopes = ["cloud-platform"]
  }

  metadata = {
    enable-oslogin         = "TRUE"
    block-project-ssh-keys = "TRUE"
    google-logging-enabled = "true"
    startup-script         = file("${path.module}/keycloak-vm.sh")
    keycloak-data-device   = local.keycloak_data_device
    keycloak-image         = local.keycloak_image
    keycloak-registry      = local.registry_host
    keycloak-start         = local.keycloak_start
    keycloak-realm         = var.keycloak_realm
    keycloak-realm-vars    = join(" ", local.realm_variables)
    keycloak-environment   = join("\n", [for name, value in local.keycloak_environment : "${name}=${value}"])
    keycloak-secrets       = join("\n", local.keycloak_secret_versions)
  }

  lifecycle {
    # The family cos-stable moves to a newer image: that must not replace the VM.
    ignore_changes = [boot_disk[0].initialize_params[0].image]

    precondition {
      condition     = local.realm_variables_missing == ""
      error_message = "Keycloak lacks these realm variables: ${local.realm_variables_missing}."
    }
  }

  depends_on = [
    google_secret_manager_secret_iam_member.idp,
    google_project_iam_member.keycloak_writes_logs,
    google_artifact_registry_repository_iam_member.keycloak_pulls,
  ]
}

# The VM pulls the image of Keycloak through the remote repository of quay.io. Cloud Run
# pulled it with the service agent of Google, which needed no binding.
resource "google_artifact_registry_repository_iam_member" "keycloak_pulls" {
  repository = google_artifact_registry_repository.quay.id
  location   = google_artifact_registry_repository.quay.location
  role       = "roles/artifactregistry.reader"
  member     = google_service_account.keycloak.member
}

# The group has the one VM. The backend service of Keycloak reaches it by the named port.
resource "google_compute_instance_group" "keycloak" {
  name      = "${local.name}-idp"
  zone      = local.zone
  network   = var.network
  instances = [google_compute_instance.keycloak.self_link]

  named_port {
    name = "keycloak"
    port = local.keycloak_port
  }
}
