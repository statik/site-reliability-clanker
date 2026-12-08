# What the home adds to the network of the person: Cloud NAT for the subnet, and three firewall
# rules that admit traffic to the core and to Keycloak only. Nothing of the home has an external IP address.
# The egress rules of the runners are in runner.tf.

# The VMs of the subnet reach the registries of images and packages through Cloud NAT.
# Google APIs answer through Private Google Access.
resource "google_compute_router" "this" {
  count = var.nat_exists ? 0 : 1

  name    = local.name
  region  = var.region
  network = var.network

  depends_on = [google_project_service.home]
}

resource "google_compute_router_nat" "this" {
  count = var.nat_exists ? 0 : 1

  name                               = local.name
  router                             = google_compute_router.this[0].name
  region                             = var.region
  nat_ip_allocate_option             = "AUTO_ONLY"
  source_subnetwork_ip_ranges_to_nat = "LIST_OF_SUBNETWORKS"

  subnetwork {
    name                    = data.google_compute_subnetwork.this.self_link
    source_ip_ranges_to_nat = ["ALL_IP_RANGES"]
  }

  log_config {
    enable = true
    filter = "ERRORS_ONLY"
  }
}

locals {
  # IAP TCP forwarding connects from this range (#410).
  iap_range = "35.235.240.0/20"
  # The health checks of Google Cloud come from these ranges.
  health_check_ranges = ["35.191.0.0/16", "130.211.0.0/22"]
}

# The tunnel of the desktop app: IAP reaches the relay port of the core, and nothing else.
resource "google_compute_firewall" "relay" {
  name        = "${local.name}-iap-relay"
  network     = var.network
  description = "IAP TCP forwarding to the relay port of the S.R.C. core ${var.env_name}"
  direction   = "INGRESS"
  priority    = 1000

  source_ranges           = [local.iap_range]
  target_service_accounts = [google_service_account.core.email]

  allow {
    protocol = "tcp"
    ports    = [tostring(local.relay_port)]
  }
}

# The proxies of the load balancer and its health checks reach the core on its port.
resource "google_compute_firewall" "load_balancer" {
  name        = "${local.name}-lb"
  network     = var.network
  description = "The load balancer to the S.R.C. core ${var.env_name}"
  direction   = "INGRESS"
  priority    = 1000

  source_ranges           = concat(local.health_check_ranges, [var.proxy_subnet_range])
  target_service_accounts = [google_service_account.core.email]

  allow {
    protocol = "tcp"
    ports    = [tostring(local.core_port)]
  }
}

# The proxies of the load balancer and its health checks reach Keycloak on its port. No rule
# opens SSH: OS Login and the IAP tunnel are the ways to sign in.
resource "google_compute_firewall" "keycloak" {
  name        = "${local.name}-idp"
  network     = var.network
  description = "The load balancer to Keycloak of the S.R.C. environment ${var.env_name}"
  direction   = "INGRESS"
  priority    = 1000

  source_ranges           = concat(local.health_check_ranges, [var.proxy_subnet_range])
  target_service_accounts = [google_service_account.keycloak.email]

  allow {
    protocol = "tcp"
    ports    = [tostring(local.keycloak_port)]
  }
}
