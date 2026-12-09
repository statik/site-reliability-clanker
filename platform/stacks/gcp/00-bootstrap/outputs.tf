output "state_backend" {
  description = "Backend configuration for the other layers. Add prefix = <env_name>/<layer>."
  value = {
    bucket = module.state_bucket.name
  }
}

output "project_id" {
  description = "Project of the environment: the input project_id of the other layers."
  value       = var.project_id
}

output "region" {
  description = "Region of the environment: the input region of the other layers."
  value       = var.region
}

output "evidence_bucket" {
  description = "Bucket for audit evidence and backups."
  value       = module.evidence_bucket.name
}

output "identities" {
  description = "Service account email of each agent identity."
  value       = module.agent_identities.identities
}

output "permission_guard" {
  description = "ID of the IAM deny policy that covers the agent identities. Empty when deny_guard is false."
  value       = module.agent_identities.permission_guard
}

output "deny_guard" {
  description = "Whether an IAM deny policy covers the agent identities. false: the person chose to run without it, and the installer records that choice."
  value       = module.agent_identities.deny_guard
}

output "clanker_ttl" {
  description = "Value of the clanker_ttl label. The other layers read it."
  value       = local.clanker_ttl
}

output "node_service_account" {
  description = "Email of the service account for GKE nodes."
  value       = module.agent_identities.node_service_account
}

output "backup_bucket" {
  description = "Bucket for database backups. 30-data gives it as its output backup_bucket."
  value       = module.backup_bucket.name
}

output "postgres_admin_secret" {
  description = "ID of the secret for the admin password of the database. 30-data writes the password into it."
  value       = google_secret_manager_secret.postgres_admin.id
}
