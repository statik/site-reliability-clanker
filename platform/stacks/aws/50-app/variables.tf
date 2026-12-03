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

variable "required_tags" {
  description = <<-EOT
    Tags that the organization requires on what an account creates. The provider puts them
    on each resource of this layer, with the clanker_* tags, which win on a clash. The core
    gives them to each layer from its setting CLANKER_AWS_LAYER_VARIABLES. Never write them
    into a file in the public repository.
  EOT
  type        = map(string)
  default     = {}
}

variable "host_inputs_revision" {
  description = "Revision of the inputs of each host pack that the core wrote into the parameters of its host, by the name of the pack: a keyed hash that tells nothing about a value. A new revision runs the step licence of the pack (docs/PACKS.md E.12)."
  type        = map(number)
  default     = {}

  validation {
    condition = alltrue([
      for revision in values(var.host_inputs_revision) : revision >= 1 && floor(revision) == revision
    ])
    error_message = "Each revision in host_inputs_revision must be a whole number of 1 or more."
  }
}
