variable "name" {
  description = "Globally unique bucket name."
  type        = string
}

variable "location" {
  description = "Bucket location, for example a region."
  type        = string
}

variable "force_destroy" {
  description = "Delete the objects when the bucket is destroyed."
  type        = bool
  default     = false
}

variable "noncurrent_versions" {
  description = <<-EOT
    Number of noncurrent versions of each object that the bucket keeps. Cloud Storage deletes
    the older ones. null keeps every version.
  EOT
  type        = number
  default     = 20

  validation {
    condition = var.noncurrent_versions == null || try(
      var.noncurrent_versions >= 1 && floor(var.noncurrent_versions) == var.noncurrent_versions,
      false,
    )
    error_message = "noncurrent_versions must be null or a whole number that is 1 or more."
  }
}
