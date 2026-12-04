output "core_url" {
  description = "URL of the dashboard and the API: CLANKER_PUBLIC_URL."
  value       = local.core_url
}

output "idp_url" {
  description = "URL of Keycloak. The stack creates no user of its master realm."
  value       = local.idp_url
}

output "oidc_issuer" {
  description = "Issuer of the realm: CLANKER_OIDC_ISSUER."
  value       = local.oidc_issuer
}

output "admin_email" {
  description = "Email address of the first admin of the core and of its user in Keycloak."
  value       = local.admin_email
}

output "approver_email" {
  description = "Email address of the second user in Keycloak, an approver of the core."
  value       = local.approver_email
}

output "admin_password" {
  description = "Password of the admin in Keycloak."
  value       = random_password.user["admin"].result
  sensitive   = true
}

output "approver_password" {
  description = "Password of the second user in Keycloak."
  value       = random_password.user["approver"].result
  sensitive   = true
}

output "core_service_account" {
  description = "Email of the service account of the core: the broker_principal of 00-bootstrap, as serviceAccount:<email>."
  value       = google_service_account.core.email
}

output "secret_prefix" {
  description = "The settings of the core are the secrets whose ID is this prefix and a setting name."
  value       = "clanker-${var.env_name}-"
}

output "name_servers" {
  description = "The name servers of the zone of dns_domain: the NS records to add in its parent zone."
  value       = google_dns_managed_zone.this.name_servers
}

output "dns_domain" {
  description = "The domain of the zone of the names."
  value       = var.dns_domain
}

output "certificate" {
  description = "The certificate of the two names, as projects/<project>/locations/<region>/certificates/<name>."
  value       = google_certificate_manager_certificate.this.id
}

output "load_balancer_address" {
  description = "The internal address of the load balancer, the address of the two names."
  value       = google_compute_address.load_balancer.address
}

output "database_instance" {
  description = "The name of the Cloud SQL instance of the core."
  value       = google_sql_database_instance.core.name
}

output "image_registry" {
  description = "Registry host and path prefix of the release images: an input of 10-network."
  value       = local.image_registry
}

output "core_backend_service" {
  description = "The backend service of the core, which the group of the core joins."
  value       = google_compute_region_backend_service.core.id
}

output "core_health_check" {
  description = "The health check of the core on /livez, for the autohealing of its group."
  value       = google_compute_region_health_check.core.id
}

output "image_bucket" {
  description = "The bucket through which the installer imports the image of the core."
  value       = google_storage_bucket.images.name
}

output "core_zone" {
  description = "The zone of the group of the core and of Keycloak."
  value       = local.zone
}

output "core_group" {
  description = "The managed instance group of the core, or empty in phase 1: the --group of clanker tunnel."
  value       = local.phase_two ? google_compute_instance_group_manager.core[0].name : ""
}

output "keycloak_instance" {
  description = "The VM of Keycloak."
  value       = google_compute_instance.keycloak.name
}
