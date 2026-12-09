output "namespace" {
  value       = kubernetes_namespace_v1.app.metadata[0].name
  description = "Namespace of the application. It has the name of the pack."
}

output "workloads_namespace" {
  value       = try(kubernetes_namespace_v1.workloads[0].metadata[0].name, "")
  description = "Namespace <name>-workloads for the pods that the application starts. Empty when workloads_namespace is false."
}

output "secret_name" {
  value       = kubernetes_secret_v1.database.metadata[0].name
  description = "Secret with the credential of the role of the application: PGHOST, PGPORT, PGDATABASE, PGUSER, PGPASSWORD, PGSSLMODE and DATABASE_URL."
}

output "shared_volume_claim" {
  value       = kubernetes_persistent_volume_claim_v1.shared.metadata[0].name
  description = "ReadWriteMany claim of the application."
}

output "database_password" {
  value       = random_password.database.result
  sensitive   = true
  description = "Password of the database role of the pack. A host of the pack reads it from a parameter of its own (docs/PACKS.md E.6)."
}
