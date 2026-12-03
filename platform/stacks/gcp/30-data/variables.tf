variable "env_name" {
  description = "Environment name, for example gcp-sandbox. 00-bootstrap gives the rule."
  type        = string

  validation {
    condition = (
      can(regex("^[a-z][a-z0-9-]{1,11}[a-z0-9]$", var.env_name)) &&
      !can(regex("(^|-)(core|[0-9]{2})(-|$)", var.env_name))
    )
    error_message = "env_name must be 3 to 13 lowercase letters, digits or hyphens, start with a letter, not end with a hyphen, and have no part between hyphens that is core or two digits."
  }
}

variable "state_location" {
  description = "Name of the Cloud Storage bucket for OpenTofu state."
  type        = string
}

variable "project_id" {
  description = "Google Cloud project that holds the environment."
  type        = string
}

variable "region" {
  description = "Google Cloud region, for example us-central1."
  type        = string
}

variable "postgres_version" {
  description = "PostgreSQL version, for example 17.5. Cloud SQL uses only the major version."
  type        = string
}

variable "postgres_storage_gb" {
  description = "Database storage in GB. The minimum is 10."
  type        = number
}

variable "shared_fs_capacity_gb" {
  description = "Shared file system capacity in GiB. The minimum is 1024."
  type        = number
}

variable "backup_retention_days" {
  description = "Number of daily automatic database backups to keep."
  type        = number
}

variable "deletion_protection" {
  description = "Refuse to destroy the database. Set false for an environment that has a TTL."
  type        = bool
  default     = true
}
