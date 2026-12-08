output "layers" {
  description = "The layers above 00-bootstrap. Each has an applier and a state."
  value       = local.layers
}

output "identities" {
  description = "Service account email of each agent identity."
  value       = { for name, account in google_service_account.agent : name => account.email }
}

output "permission_guard" {
  description = "ID of the IAM deny policy that covers the agent identities. Empty when deny_guard is false."
  value       = try(google_iam_deny_policy.guard[0].id, "")
}

output "deny_guard" {
  description = "Whether an IAM deny policy covers the agent identities. false: the person chose to run without it."
  value       = var.deny_guard
}

output "node_service_account" {
  description = "Email of the service account for GKE nodes."
  value       = google_service_account.node.email
}
