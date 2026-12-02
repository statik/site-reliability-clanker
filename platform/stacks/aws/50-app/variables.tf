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
