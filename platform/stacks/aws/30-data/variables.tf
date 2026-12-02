variable "env_name" {
  description = "Environment name, for example aws-sandbox."
  type        = string
}

variable "state_location" {
  description = "Name of the S3 bucket that holds OpenTofu state."
  type        = string
}

variable "region" {
  description = "AWS region of the environment."
  type        = string
}

variable "eks_token_command" {
  description = <<-EOT
    The clanker program that the kubernetes and helm providers run for the token of the EKS
    cluster: `clanker eks token`. The runner and the installer give their own path.
  EOT
  type        = string
  default     = "clanker"
}

variable "postgres_version" {
  description = "Full PostgreSQL version, for example 17.10."
  type        = string
}

variable "postgres_storage_gb" {
  description = "Database storage in GiB."
  type        = number
}

variable "shared_fs_capacity_gb" {
  description = <<-EOT
    Shared file system capacity in GiB. EFS is elastic and has no size setting. This layer only
    passes the value on in an output, and 40-platform uses it as the size of the claim.
  EOT
  type        = number
}

variable "backup_retention_days" {
  description = "Retention for automatic database backups, in days."
  type        = number
}

variable "required_tags" {
  description = <<-EOT
    Tags that the organization requires on what an account creates, for example through a
    service control policy that refuses a create without them. The provider puts them on
    each resource of this layer, with the clanker_* tags, which win on a clash. The installer
    finds them, and the core gives them to each layer from its setting
    CLANKER_AWS_LAYER_VARIABLES. Never write them into a file in the public repository.
  EOT
  type        = map(string)
  default     = {}
}
