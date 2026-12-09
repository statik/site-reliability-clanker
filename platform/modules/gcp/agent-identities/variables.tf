variable "project_id" {
  description = "Project that holds the environment."
  type        = string
}

variable "env_name" {
  description = <<-EOT
    Environment name. The service accounts are clanker-<env_name>-<role>, with 30 characters
    at most, so it has 13 characters at most.
  EOT
  type        = string

  validation {
    condition = (
      can(regex("^[a-z][a-z0-9-]{1,11}[a-z0-9]$", var.env_name)) &&
      !can(regex("(^|-)(core|[0-9]{2})(-|$)", var.env_name))
    )
    error_message = "env_name must be 3 to 13 lowercase letters, digits or hyphens, start with a letter, not end with a hyphen, and have no part between hyphens that is core or two digits."
  }
}

variable "state_bucket" {
  description = "Name of the OpenTofu state bucket."
  type        = string
}

variable "broker_principal" {
  description = <<-EOT
    The service account of the control plane, as serviceAccount:<email>. It is the only member
    that can mint tokens for the agent identities.
  EOT
  type        = string

  validation {
    condition = can(regex(
      "^serviceAccount:[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\\.iam\\.gserviceaccount\\.com$",
      var.broker_principal,
    ))
    error_message = "broker_principal must be serviceAccount:<name>@<project>.iam.gserviceaccount.com, the service account of the control plane."
  }
}

variable "postgres_admin_secret" {
  description = "ID of the Secret Manager secret for the admin password of the database of 30-data."
  type        = string
}

variable "deny_guard" {
  description = "Make the IAM deny policy that covers the agent identities. It needs roles/iam.denyAdmin on the organization."
  type        = bool
}
