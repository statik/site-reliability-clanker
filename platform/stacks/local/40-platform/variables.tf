variable "env_name" {
  type        = string
  description = "Environment name."
}

variable "state_location" {
  type        = string
  description = "Absolute path of the directory that holds the OpenTofu state files."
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
  type        = number
  description = "Host port that serves Paperboat."
  default     = 8088
}

variable "shared_fs_claim_gb" {
  type        = number
  description = "Size of the shared volume claim in GiB."
  default     = 1
}

variable "collector_endpoint" {
  type        = string
  description = "Address of the control plane for the data of the collector, for example http://host:7070/otlp. Empty: no collector."
  default     = ""
}

variable "collector_token" {
  type        = string
  sensitive   = true
  description = "Token that the collector sends to the control plane."
  default     = ""
}
