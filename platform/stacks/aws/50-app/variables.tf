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

variable "pack_inputs_revision" {
  description = "Revision of the inputs of each pack from the core, by the name of the pack. The module of a host pack refuses a revision: the step that brings inputs to a host is not built yet."
  type        = map(number)
  default     = {}
}
