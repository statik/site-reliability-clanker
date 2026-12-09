variable "env_name" {
  type        = string
  description = "Environment name."
}

variable "packs" {
  type        = list(string)
  description = "Names of the application packs of the environment, in the order of their installation. Each gets its namespace, its database role, its database, the Secret <name>-db and the claim <name>-shared."

  validation {
    condition     = length(var.packs) > 0 && alltrue([for name in var.packs : can(regex("^[a-z][a-z0-9-]{0,30}$", name))])
    error_message = "Set packs to the names of the packs: each a lowercase letter, then up to 30 lowercase letters, digits or hyphens."
  }

  validation {
    condition     = length(distinct(var.packs)) == length(var.packs)
    error_message = "A pack is in packs once."
  }
}

variable "workloads_namespaces" {
  type        = list(string)
  description = "Packs that get a second namespace <name>-workloads for the pods that the application starts, such as the workspaces of Coder. Only the applier of 50-app gets rights there: no runbook, no debug session and not the collector."
  default     = []

  validation {
    condition     = alltrue([for name in var.workloads_namespaces : contains(var.packs, name)])
    error_message = "Each name in workloads_namespaces must be in packs."
  }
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
  description = "How the step before the destroy of the claim of a pack reaches the cluster to end the pods that still mount the claim (`clanker claim release`, #191): the EKS cluster, or with no eks the kubeconfig in KUBE_CONFIG_PATH, as on the local target. Null: no such step, as on a target whose removal is not built."
  default     = null
}

variable "public_port" {
  type        = number
  description = "Port of the public listener."
  default     = 80
}

variable "app_domain" {
  type        = string
  description = "Domain of the host names of the applications. A route with a host name gets <name>.<app_domain>. Empty: no application has a host name."
  default     = ""

  validation {
    condition     = var.app_domain == "" || can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?[.])+[a-z]{2,63}$", var.app_domain))
    error_message = "Set app_domain to a DNS domain in lowercase, such as 127-0-0-1.sslip.io, or to \"\"."
  }
}

variable "rewrite_cluster_dns" {
  type        = bool
  description = "Make the DNS of the cluster answer each name under app_domain with the Service of Envoy, so that a pod reaches the URL of an application through the gateway. For a domain whose public DNS answer does not reach the gateway from a pod, such as 127-0-0-1.sslip.io on the local target. It writes the Corefile of the ConfigMap kube-system/coredns."
  default     = false
}

variable "postgres_host" {
  type        = string
  description = "Private host name of Postgres."
}

variable "postgres_port" {
  type        = number
  description = "Postgres port."
}

variable "postgres_sslmode" {
  type        = string
  description = "libpq sslmode for connections to Postgres: disable, require, verify-ca or verify-full."

  validation {
    condition     = contains(["disable", "require", "verify-ca", "verify-full"], var.postgres_sslmode)
    error_message = "Set postgres_sslmode to disable, require, verify-ca or verify-full. Some drivers of applications refuse other modes."
  }
}

variable "postgres_admin_password" {
  type        = string
  sensitive   = true
  description = "Password of the postgres user, the administrator of the server."
}

variable "rwx_storage_class" {
  type        = string
  description = "StorageClass that supports ReadWriteMany."
}

variable "shared_fs_capacity_gb" {
  type        = number
  description = "Size of the shared volume claim in GiB."
}

variable "node_port" {
  type        = number
  description = "Node port of the Envoy Service. 0 makes it a LoadBalancer Service."
  default     = 0

  validation {
    condition     = var.node_port == 0 || (var.node_port >= 30000 && var.node_port <= 32767)
    error_message = "Set node_port to 0 or to a port from 30000 to 32767."
  }
}

variable "public_address" {
  type        = string
  description = "Known public address. Empty: read it from the load balancer of the Envoy Service."
  default     = ""
}

variable "service_annotations" {
  type        = map(string)
  description = "Annotations for the load balancer Service of Envoy Gateway."
  default     = {}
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
