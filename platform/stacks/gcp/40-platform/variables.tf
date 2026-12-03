variable "env_name" {
  description = "Environment name, for example gcp-sandbox."
  type        = string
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
