variable "name" {
  type        = string
  description = "Name of the application pack. Its namespace, its database role, its database, the Secret <name>-db and the claim <name>-shared have this name."

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{0,30}$", var.name))
    error_message = "Set name to the name of the pack: a lowercase letter, then up to 30 lowercase letters, digits or hyphens."
  }
}

variable "workloads_namespace" {
  type        = bool
  description = "Make a second namespace <name>-workloads for the pods that the application starts, such as the workspaces of Coder. Only the applier of 50-app gets rights there: no runbook, no debug session and not the collector."
}

variable "labels" {
  type        = map(string)
  description = "Labels of each object: the environment and the layer."
}

variable "platform_namespace" {
  type        = string
  description = "Namespace of the platform, where the Jobs of the database and the administrator credential are."
}

variable "postgres" {
  type = object({
    host    = string
    port    = number
    sslmode = string
    admin   = string
  })
  description = "Postgres server: the private host name, the port, the libpq sslmode and the administrator user."
}

variable "postgres_admin_password" {
  type        = string
  sensitive   = true
  description = "Password of the administrator user of the server."
}

variable "psql_image" {
  type        = string
  description = "Image with psql 15 or later, by digest."
}

variable "rwx_storage_class" {
  type        = string
  description = "StorageClass that supports ReadWriteMany."
}

variable "shared_fs_capacity_gb" {
  type        = number
  description = "Size of the shared volume claim in GiB."
}

variable "collector" {
  type = object({
    name      = string
    namespace = string
  })
  description = "Service account of the collector, which gets the role view in the namespace of the application. Null: no collector."
  default     = null
}

variable "claim_release" {
  type = object({
    eks = optional(object({
      cluster = string
      region  = string
      server  = string
      ca_data = string
    }))
  })
  description = "How the step before the destroy of the claim reaches the cluster: the EKS cluster, or with no eks the kubeconfig in KUBE_CONFIG_PATH. Null: no such step."
  default     = null
}

variable "drift" {
  type = object({
    namespace_labels      = map(map(string))
    namespace_annotations = map(map(string))
    external_secrets      = list(string)
  })
  description = "The rules of drift of the environment (modules/shared/drift): the labels and annotations that each namespace keeps, and the Secrets <namespace>/<name> that another tool supplies."
  default = {
    namespace_labels      = {}
    namespace_annotations = {}
    external_secrets      = []
  }
}
