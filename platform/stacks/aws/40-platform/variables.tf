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

variable "packs" {
  type        = list(string)
  description = "Names of the application packs of the environment, in the order of their installation. Each gets its namespace, its database role, its database, the Secret <name>-db and the claim <name>-shared. The control plane writes this line."
}

variable "workloads_namespaces" {
  type        = list(string)
  description = "Packs that get the namespace <name>-workloads for the pods that the application starts. The control plane writes this line from deploy.workloads_namespace of each pack."
  default     = []
}

variable "public_port" {
  description = "Port of the public listener."
  type        = number
  default     = 80
}

variable "collector_endpoint" {
  description = "Address of the control plane for the data of the collector, for example http://host:7070/otlp. Empty: no collector."
  type        = string
  default     = ""
}

variable "collector_token" {
  description = "Token that the collector sends to the control plane."
  type        = string
  sensitive   = true
  default     = ""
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

  # The tags annotation of the load balancer is a list of key=value pairs that commas
  # separate, so a comma or an = sign in a tag would break it.
  validation {
    condition = alltrue([
      for key, value in var.required_tags : length(regexall("[,=]", "${key}${value}")) == 0
    ])
    error_message = "Keys and values of required_tags cannot hold a comma or an = sign."
  }
}
