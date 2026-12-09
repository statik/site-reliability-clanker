# A regional internal Application Load Balancer ends TLS for the core and for Keycloak. Its
# two names are in a public zone and point to an internal address of the subnet. Google
# bills such a load balancer for at least three proxies, so the stack has one forwarding
# rule only: no second rule redirects port 80.

# The proxies of the load balancer take their addresses from the proxy-only subnet of the
# region. A network has one active proxy-only subnet in each region, which every regional
# load balancer of the network shares.
resource "google_compute_subnetwork" "proxy" {
  count = var.proxy_subnet_exists ? 0 : 1

  name          = "${local.name}-proxy"
  region        = var.region
  network       = var.network
  ip_cidr_range = var.proxy_subnet_range
  purpose       = "REGIONAL_MANAGED_PROXY"
  role          = "ACTIVE"

  depends_on = [google_project_service.home]
}

resource "google_compute_address" "load_balancer" {
  name         = "${local.name}-lb"
  region       = var.region
  subnetwork   = data.google_compute_subnetwork.this.self_link
  address_type = "INTERNAL"

  depends_on = [google_project_service.home]
}

# The load balancer and the group of the core (slice 4 of #388) ask /livez, the liveness of
# the core: it answers 200 while the core makes progress, also while it waits for the writer
# lock or its database (#308).
resource "google_compute_region_health_check" "core" {
  name                = local.name
  region              = var.region
  check_interval_sec  = 15
  timeout_sec         = 5
  healthy_threshold   = 2
  unhealthy_threshold = 3

  http_health_check {
    port         = local.core_port
    request_path = "/livez"
  }

  depends_on = [google_project_service.home]
}

# The backend service of the core has no backend until the group of the core joins it
# (phase 2, core.tf). Its timeout is the longest life of a response, so the event stream of
# the dashboard starts again at most once an hour.
resource "google_compute_region_backend_service" "core" {
  name                            = local.name
  region                          = var.region
  load_balancing_scheme           = "INTERNAL_MANAGED"
  protocol                        = "HTTP"
  port_name                       = "http"
  timeout_sec                     = 3600
  connection_draining_timeout_sec = 30
  health_checks                   = [google_compute_region_health_check.core.id]

  dynamic "backend" {
    for_each = google_compute_instance_group_manager.core

    content {
      group           = backend.value.instance_group
      balancing_mode  = "UTILIZATION"
      capacity_scaler = 1
    }
  }
}

# The load balancer asks Keycloak for the discovery document of its realm, as the load
# balancer of the home stack on AWS does. The document answers 200 when Keycloak has imported
# the realm. The checks come from the proxy-only subnet and from the ranges of Google.
resource "google_compute_region_health_check" "keycloak" {
  name                = "${local.name}-idp"
  region              = var.region
  check_interval_sec  = 15
  timeout_sec         = 5
  healthy_threshold   = 2
  unhealthy_threshold = 5

  http_health_check {
    port         = local.keycloak_port
    request_path = local.discovery
  }

  depends_on = [google_project_service.home]
}

# Keycloak speaks HTTP on its port: the load balancer ends TLS.
resource "google_compute_region_backend_service" "keycloak" {
  name                  = "${local.name}-idp"
  region                = var.region
  load_balancing_scheme = "INTERNAL_MANAGED"
  protocol              = "HTTP"
  port_name             = "keycloak"
  health_checks         = [google_compute_region_health_check.keycloak.id]

  backend {
    group           = google_compute_instance_group.keycloak.id
    balancing_mode  = "UTILIZATION"
    capacity_scaler = 1
  }
}

# A request for another name goes to the dashboard. The root of the Keycloak name is the
# welcome page of Keycloak, which asks for an admin "with local access" that no request
# through the load balancer has (#228), so it redirects to the dashboard too.
resource "google_compute_region_url_map" "this" {
  name   = local.name
  region = var.region

  default_url_redirect {
    host_redirect          = local.core_host
    https_redirect         = true
    redirect_response_code = "FOUND"
    strip_query            = true
  }

  host_rule {
    hosts        = [local.core_host]
    path_matcher = "core"
  }

  host_rule {
    hosts        = [local.idp_host]
    path_matcher = "idp"
  }

  path_matcher {
    name            = "core"
    default_service = google_compute_region_backend_service.core.id
  }

  path_matcher {
    name            = "idp"
    default_service = google_compute_region_backend_service.keycloak.id

    route_rules {
      priority = 1

      match_rules {
        full_path_match = "/"
      }

      url_redirect {
        host_redirect          = local.core_host
        path_redirect          = "/"
        https_redirect         = true
        redirect_response_code = "FOUND"
        strip_query            = true
      }
    }
  }
}

resource "google_compute_region_ssl_policy" "this" {
  name            = local.name
  region          = var.region
  profile         = "MODERN"
  min_tls_version = "TLS_1_2"

  depends_on = [google_project_service.home]
}

resource "google_compute_region_target_https_proxy" "this" {
  name                             = local.name
  region                           = var.region
  url_map                          = google_compute_region_url_map.this.id
  certificate_manager_certificates = [google_certificate_manager_certificate.this.id]
  ssl_policy                       = google_compute_region_ssl_policy.this.id
}

resource "google_compute_forwarding_rule" "https" {
  name                  = local.name
  region                = var.region
  load_balancing_scheme = "INTERNAL_MANAGED"
  ip_protocol           = "TCP"
  port_range            = "443"
  network               = var.network
  subnetwork            = data.google_compute_subnetwork.this.self_link
  ip_address            = google_compute_address.load_balancer.id
  target                = google_compute_region_target_https_proxy.this.id
  network_tier          = "PREMIUM"

  # The proxies need the proxy-only subnet before the rule exists.
  depends_on = [google_compute_subnetwork.proxy]
}
