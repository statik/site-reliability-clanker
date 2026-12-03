variable "env_name" {
  description = <<-EOT
    Environment name, for example gcp-sandbox. The service accounts are
    clanker-<env_name>-<role>, with 30 characters at most, so it has 13 characters at most.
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

variable "state_location" {
  description = "Name of the Cloud Storage bucket for OpenTofu state. This layer creates it."
  type        = string
}

variable "broker_principal" {
  description = <<-EOT
    The service account of the control plane, for example
    serviceAccount:clanker-sandbox-core@my-project.iam.gserviceaccount.com. It is the only
    member that can mint tokens for the agent identities.
  EOT
  type        = string
}

variable "ttl_hours" {
  description = "Lifetime of the environment in hours. 0 means no TTL."
  type        = number

  validation {
    condition     = var.ttl_hours >= 0 && floor(var.ttl_hours) == var.ttl_hours
    error_message = "ttl_hours must be a whole number that is 0 or more."
  }
}

variable "project_id" {
  description = "Google Cloud project that holds the environment."
  type        = string
}

variable "region" {
  description = "Google Cloud region, for example us-central1."
  type        = string
}

variable "deny_guard" {
  description = <<-EOT
    Make the IAM deny policy clanker-<env_name>-agent-guard. The identity that applies this
    layer then needs roles/iam.denyAdmin, which Google Cloud grants only on the organization.
    false: the person chose to run without the deny policy, and the plan warns.
  EOT
  type        = bool
  default     = true
}
