# The core: the Nanos image of the release on one VM, in a zonal managed instance group of one
# that recreates the VM when /livez fails, behind the backend service of the core. Phase 2:
# the image exists only after the installer imported it (core_image).

locals {
  phase_two = var.core_image != null

  # The core reads every other setting from Secret Manager (settings.tf), also the two of the
  # relay of the tunnel. The disk image is the same for each installation, so the attribute
  # clanker-env names the environment whose secrets the core reads.
  core_metadata = {
    clanker-env = var.env_name
  }

  # The time that a new VM has before a failed /livez counts. /livez answers 200 from the
  # boot of the core while it makes progress, and 503 after 2 minutes without progress
  # (cmd/clanker/startgate.go). The group of the core on AWS has the same grace.
  core_initial_delay = 300
}

# The VM of the core: e2-small, x86-64. The x86-64 image of the release asks for virtio-net:
# the gVNIC driver of Nanos 0.1.55 brings up no network (nanovms/nanos#2209). It boots without
# UEFI, so it cannot be a Shielded VM, and step 2 of the installer stops when an organization
# policy requires one. The template has no shielded_instance_config: Compute Engine refuses
# that block, even with each option off, for an image that is not UEFI-compatible. No external address: the VM reaches the Google APIs through Private
# Google Access, and GitHub through Cloud NAT.
resource "google_compute_region_instance_template" "core" {
  count = local.phase_two ? 1 : 0

  name_prefix  = "${local.name}-"
  region       = var.region
  description  = "The core of the S.R.C. control plane ${var.env_name}"
  machine_type = "e2-small"
  labels       = local.labels
  metadata     = local.core_metadata

  disk {
    source_image = var.core_image
    boot         = true
    auto_delete  = true
    disk_type    = "pd-balanced"
    disk_size_gb = 10
    labels       = local.labels
  }

  network_interface {
    subnetwork = data.google_compute_subnetwork.this.self_link
    nic_type   = "VIRTIO_NET"
  }

  service_account {
    email  = google_service_account.core.email
    scopes = ["cloud-platform"]
  }

  scheduling {
    automatic_restart   = true
    on_host_maintenance = "MIGRATE"
  }

  # A new image is a new template. The group moves to it before the old one goes.
  lifecycle {
    create_before_destroy = true
  }

  depends_on = [google_project_service.home]
}

# One VM in the zone of Keycloak. The group recreates a VM that fails /livez three times after
# its initial delay, or that stops: Nanos powers the VM off when the program of the core ends.
# A new template replaces the VM with no surge, as the group of the core on AWS does: the
# writer lock of the database admits one core, so the old core stops first.
resource "google_compute_instance_group_manager" "core" {
  count = local.phase_two ? 1 : 0

  name               = local.name
  zone               = local.zone
  description        = "The core of the S.R.C. control plane ${var.env_name}"
  base_instance_name = local.name
  target_size        = 1

  version {
    name              = "core"
    instance_template = google_compute_region_instance_template.core[0].self_link
  }

  named_port {
    name = "http"
    port = local.core_port
  }

  auto_healing_policies {
    health_check      = google_compute_region_health_check.core.id
    initial_delay_sec = local.core_initial_delay
  }

  update_policy {
    type                  = var.core_update_type
    minimal_action        = "REPLACE"
    replacement_method    = "SUBSTITUTE"
    max_surge_fixed       = 0
    max_unavailable_fixed = 1
  }

  all_instances_config {
    labels = local.labels
  }

  # The apply ends when the VM runs and the group has no action left, after the initial delay.
  wait_for_instances        = true
  wait_for_instances_status = "STABLE"

  timeouts {
    create = "15m"
    update = "15m"
  }

  # The core reads its settings and its database when it starts, and runs the jobs of the
  # runners with its roles on them. It reaches Keycloak through the load balancer, whose
  # backend service of the core this group joins, so the group cannot wait for the load
  # balancer: the core waits for Keycloak itself, with /livez at 200.
  depends_on = [
    google_secret_manager_secret_version.core,
    google_secret_manager_secret_iam_member.core,
    google_project_iam_member.core_lists_secrets,
    google_sql_user.core,
    google_sql_database.core,
    google_compute_forwarding_rule.database,
    google_compute_firewall.load_balancer,
    google_compute_firewall.relay,
    google_cloud_run_v2_job_iam_member.core,
  ]
}

# The installer uploads the disk image of a release here, has Compute Engine make the image
# of the core from the object, and deletes the object. Cloud Storage deletes an object that a
# failed run left after a day. Only the person who installs writes it: the stack grants no
# role on it.
resource "google_storage_bucket" "images" {
  name                        = "${local.name}-${var.project_id}"
  location                    = var.region
  storage_class               = "STANDARD"
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = true

  lifecycle_rule {
    condition {
      age = 1
    }
    action {
      type = "Delete"
    }
  }

  # An object of the upload is not kept after its deletion.
  soft_delete_policy {
    retention_duration_seconds = 0
  }

  depends_on = [google_project_service.home]
}
