variable "env_name" {
  description = "Environment name. Used in role and policy names and in state object keys."
  type        = string
}

variable "broker_principal" {
  description = "ARN of the IAM principal that the broker runs as. Only it can assume the roles."
  type        = string

  validation {
    condition     = can(regex("^arn:aws[a-z-]*:(iam|sts)::[0-9]{12}:.+$", var.broker_principal))
    error_message = "broker_principal must be the ARN of an IAM role or user. It cannot be empty."
  }
}

variable "applier_layers" {
  description = "Layers that get an applier role."
  type        = list(string)
}

variable "state_bucket_arn" {
  description = "ARN of the OpenTofu state bucket."
  type        = string
}

variable "evidence_bucket_arn" {
  description = "ARN of the audit evidence bucket."
  type        = string
}

variable "core_parameter_path" {
  description = <<-EOT
    Parameter Store path of the settings of the control plane. No agent role can read a
    parameter at this path or below it. The installer keeps the settings below /src/<name>,
    so the default /src covers every installation in the account.
  EOT
  type        = string
  default     = "/src"

  validation {
    condition     = can(regex("^(/[A-Za-z0-9_.-]+)+$", var.core_parameter_path))
    error_message = "core_parameter_path must start with / and not end with /, for example /src."
  }
}

variable "dns_zone_id" {
  description = <<-EOT
    ID of the public Route 53 zone that holds the record of the applications of the packs,
    *.<app_domain> (40-platform). Empty: there is no record, and no agent role gets a right in
    Route 53.
  EOT
  type        = string
  default     = ""

  validation {
    condition     = var.dns_zone_id == "" || can(regex("^[A-Z0-9]{1,32}$", var.dns_zone_id))
    error_message = "dns_zone_id must be the ID of a Route 53 zone, such as Z0123456789ABCDEFGHIJ, or \"\"."
  }
}

variable "app_domain" {
  description = <<-EOT
    Domain of the host names of the packs, src-<env>.<zone>. applier-40-platform may change
    the one record *.<app_domain> in the zone of dns_zone_id and no other record. Set both or
    neither.
  EOT
  type        = string
  default     = ""

  validation {
    condition     = (var.app_domain == "") == (var.dns_zone_id == "")
    error_message = "Set dns_zone_id and app_domain together, or neither."
  }

  validation {
    condition     = var.app_domain == "" || can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?[.])+[a-z]{2,63}$", var.app_domain))
    error_message = "app_domain must be a DNS domain in lowercase, such as src-prod.example.com."
  }
}
