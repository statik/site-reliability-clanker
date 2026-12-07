output "name" {
  description = "Bucket name."
  value       = google_storage_bucket.this.name
}

output "lifecycle_rule" {
  description = "Lifecycle rules of the bucket. Empty when it keeps every version."
  value       = google_storage_bucket.this.lifecycle_rule
}
