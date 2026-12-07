resource "google_storage_bucket" "this" {
  name     = var.name
  location = var.location

  storage_class               = "STANDARD"
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = var.force_destroy

  versioning {
    enabled = true
  }

  # Cloud Storage counts the live version as a newer version of each noncurrent one, so a
  # noncurrent version with noncurrent_versions + 1 newer versions is the first one to go.
  dynamic "lifecycle_rule" {
    for_each = var.noncurrent_versions == null ? [] : [var.noncurrent_versions]

    content {
      condition {
        with_state         = "ARCHIVED"
        num_newer_versions = lifecycle_rule.value + 1
      }
      action {
        type = "Delete"
      }
    }
  }
}
