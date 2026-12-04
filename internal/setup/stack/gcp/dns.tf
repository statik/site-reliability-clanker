# The names of the core and of Keycloak, and their certificate.
#
# The zone is a public zone for dns_domain, a subdomain that the person delegates to it from
# its parent zone, for example on Route 53: the installer prints the NS records of the
# output name_servers. Google issues the certificate only after the delegation, when its
# DNS authorization records answer.

resource "google_dns_managed_zone" "this" {
  name        = local.name
  dns_name    = "${var.dns_domain}."
  description = "The names of the S.R.C. control plane ${var.env_name}"
  visibility  = "public"

  depends_on = [google_project_service.home]
}

# One authorization for each name. PER_PROJECT_RECORD gives a CNAME record of this project
# for the name, so another project cannot use it.
resource "google_certificate_manager_dns_authorization" "this" {
  for_each = { core = local.core_host, idp = local.idp_host }

  name     = "${local.name}-${each.key}"
  location = var.region
  domain   = each.value
  type     = "PER_PROJECT_RECORD"

  depends_on = [google_project_service.home]
}

resource "google_dns_record_set" "authorization" {
  for_each = google_certificate_manager_dns_authorization.this

  managed_zone = google_dns_managed_zone.this.name
  name         = each.value.dns_resource_record[0].name
  type         = each.value.dns_resource_record[0].type
  ttl          = 300
  rrdatas      = [each.value.dns_resource_record[0].data]
}

resource "google_certificate_manager_certificate" "this" {
  name        = local.name
  location    = var.region
  description = "The names of the S.R.C. control plane ${var.env_name}"

  managed {
    domains            = [local.core_host, local.idp_host]
    dns_authorizations = [for authorization in google_certificate_manager_dns_authorization.this : authorization.id]
  }

  # Google checks the authorizations while it issues the certificate.
  depends_on = [google_dns_record_set.authorization]
}

resource "google_dns_record_set" "host" {
  for_each = { core = local.core_host, idp = local.idp_host }

  managed_zone = google_dns_managed_zone.this.name
  name         = "${each.value}."
  type         = "A"
  ttl          = 300
  rrdatas      = [google_compute_address.load_balancer.address]
}
