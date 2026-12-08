variable "env_name" {
  description = <<-EOT
    Environment name, the same as in 00-bootstrap, for example prod. The service account of
    Keycloak is clanker-<env_name>-core-idp, with 30 characters at most, so the name has 13
    characters at most.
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

variable "project_id" {
  description = "Google Cloud project of the environment."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", var.project_id))
    error_message = "project_id must be the ID of a Google Cloud project."
  }
}

variable "region" {
  description = "Google Cloud region, for example us-central1. The subnet must be in it."
  type        = string

  validation {
    condition     = can(regex("^[a-z]+-[a-z]+[0-9]+$", var.region))
    error_message = "region must be a Google Cloud region such as us-central1."
  }
}

variable "network" {
  description = <<-EOT
    The VPC network of the person, as projects/<project>/global/networks/<name>. The stack
    adds a proxy-only subnet (unless proxy_subnet_exists), a Cloud Router with Cloud NAT
    (unless nat_exists) and two firewall rules to it, and changes nothing else.
  EOT
  type        = string

  validation {
    condition = can(regex(
      "^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/global/networks/[a-z]([-a-z0-9]{0,61}[a-z0-9])?$",
      var.network,
    ))
    error_message = "network must be projects/<project>/global/networks/<name>."
  }
}

variable "subnet" {
  description = <<-EOT
    A subnet of network in the region, as projects/<project>/regions/<region>/subnetworks/<name>,
    with Private Google Access. The load balancer, the endpoint of the database and later the
    core take their addresses from it.
  EOT
  type        = string

  validation {
    condition = can(regex(
      "^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/regions/[a-z0-9-]+/subnetworks/[a-z]([-a-z0-9]{0,61}[a-z0-9])?$",
      var.subnet,
    ))
    error_message = "subnet must be projects/<project>/regions/<region>/subnetworks/<name>."
  }
}

variable "proxy_subnet_range" {
  description = <<-EOT
    The address range of the proxy-only subnet of the region (purpose REGIONAL_MANAGED_PROXY),
    from which the proxies of the load balancer reach the core: /26 or larger. A network has
    one active proxy-only subnet in each region. With proxy_subnet_exists the network has
    it already and this is its range; otherwise the stack makes it.
  EOT
  type        = string

  validation {
    condition = (
      can(cidrhost(var.proxy_subnet_range, 0)) && !strcontains(var.proxy_subnet_range, ":") &&
      cidrsubnet(var.proxy_subnet_range, 0, 0) == var.proxy_subnet_range &&
      tonumber(split("/", var.proxy_subnet_range)[1]) <= 26
    )
    error_message = "proxy_subnet_range must be an IPv4 range of /26 or larger with no host bits, such as 10.129.0.0/23."
  }
}

variable "proxy_subnet_exists" {
  description = "The network has an active proxy-only subnet in the region already: the stack makes none."
  type        = bool
  default     = false
  nullable    = false
}

variable "nat_exists" {
  description = <<-EOT
    A Cloud NAT gateway of the region already covers the subnet: the stack makes no Cloud
    Router and no NAT. A subnet can be in one NAT gateway only.
  EOT
  type        = bool
  default     = false
  nullable    = false
}

variable "dns_domain" {
  description = <<-EOT
    The domain of the public Cloud DNS zone that the stack makes, for example
    gcp.example.com: a subdomain that its parent zone delegates to the name servers of the
    zone (the output name_servers). The names are src-<env>.<dns_domain> and
    src-<env>-idp.<dns_domain>.
  EOT
  type        = string

  validation {
    condition     = can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?[.])+[a-z]{2,63}$", var.dns_domain))
    error_message = "dns_domain must be a DNS domain in lowercase, such as gcp.example.com, with no dot at the end."
  }
}

variable "keycloak_realm" {
  description = <<-EOT
    The realm that Keycloak imports, as JSON text: the content of
    internal/setup/stack/keycloak-realm.json, which the installer gives. Keycloak replaces
    each $${NAME} in it with a variable of the container.
  EOT
  type        = string

  validation {
    condition = (
      can(jsondecode(var.keycloak_realm).realm) &&
      can(jsondecode(var.keycloak_realm).clients[0].clientId)
    )
    error_message = "keycloak_realm must be a realm in JSON with a name and one client or more."
  }
}

variable "database_tier" {
  description = <<-EOT
    The machine type of the database of the core: db-g1-small (shared core, 1.7 GB) for a
    test environment, or db-custom-1-3840 (1 vCPU, 3.75 GB) for production. Cloud SQL
    changes it in place with a restart.
  EOT
  type        = string
  default     = "db-g1-small"

  validation {
    condition     = contains(["db-g1-small", "db-custom-1-3840"], var.database_tier)
    error_message = "database_tier must be db-g1-small or db-custom-1-3840."
  }
}

variable "database_backup_days" {
  description = <<-EOT
    The daily automatic backups of the database that Cloud SQL keeps, 7 to 35. The log for
    point-in-time recovery covers the last 7 days.
  EOT
  type        = number
  default     = 7

  validation {
    condition = (
      var.database_backup_days >= 7 && var.database_backup_days <= 35 &&
      floor(var.database_backup_days) == var.database_backup_days
    )
    error_message = "database_backup_days must be a whole number from 7 to 35."
  }
}

variable "database_deletion_protection" {
  description = <<-EOT
    Cloud SQL and OpenTofu refuse to delete the database. The removal sets it to false in a
    plan of its own, after the person confirmed the removal, and then destroys the stack.
  EOT
  type        = bool
  default     = true
  nullable    = false
}

variable "database_final_backup" {
  description = <<-EOT
    Cloud SQL takes a final backup when it deletes the database, and keeps it for 30 days
    after the deletion. The removal sets it to false when the person chose no final backup.
  EOT
  type        = bool
  default     = true
  nullable    = false
}

variable "core_image" {
  description = <<-EOT
    The image of the core that the installer made from the disk image of the release, as
    projects/<project>/global/images/<name>. null is phase 1: no group of the core.
  EOT
  type        = string
  default     = null

  validation {
    condition = var.core_image == null || can(regex(
      "^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/global/images/[a-z]([-a-z0-9]{0,61}[a-z0-9])?$",
      var.core_image,
    ))
    error_message = "core_image must be projects/<project>/global/images/<name>."
  }
}

variable "runner_image_digest" {
  description = <<-EOT
    The digest of the runner index that the installer copied to <image_registry>/runner, as
    sha256:<hex>: it must list linux/amd64, which Cloud Run runs. null is phase 1: no runner
    job, no runner account and no setting CLANKER_GCP_RUNNER.
  EOT
  type        = string
  default     = null

  validation {
    condition     = var.runner_image_digest == null || can(regex("^sha256:[0-9a-f]{64}$", var.runner_image_digest))
    error_message = "runner_image_digest must be a digest sha256:<64 hex digits>."
  }
}

variable "core_update_type" {
  description = <<-EOT
    How the group of the core takes a new template. PROACTIVE replaces the core at once: phase
    2. OPPORTUNISTIC waits until Compute Engine recreates it: phase 1 of a run on an
    installation, so that a new template of a new release replaces the core once, in phase 2.
  EOT
  type        = string
  default     = "PROACTIVE"
  nullable    = false

  validation {
    condition     = contains(["PROACTIVE", "OPPORTUNISTIC"], var.core_update_type)
    error_message = "core_update_type must be PROACTIVE or OPPORTUNISTIC."
  }
}

variable "t3_approvers" {
  description = <<-EOT
    The number of people who must approve a high-risk (T3) change: 1 or 2. It becomes the
    setting CLANKER_T3_APPROVERS, which the core writes into its runbooks repository at its
    first start. null: no setting, and the core keeps the number of its source files, 2.
  EOT
  type        = number
  default     = null

  validation {
    condition     = var.t3_approvers == null || contains([1, 2], coalesce(var.t3_approvers, 0))
    error_message = "t3_approvers must be 1 or 2."
  }
}

variable "vertex_models" {
  description = <<-EOT
    The Gemini model on Vertex AI of a role of the agent (triage, explainer, author,
    investigator, reviewer), by its ID without google/, for example gemini-3.5-flash. Each
    becomes the setting CLANKER_LLM_MODEL_<ROLE>. A role that is not here gets the default
    model of the core. A preview ID can stop answering, and this replaces it.
  EOT
  type        = map(string)
  default     = {}
  nullable    = false

  validation {
    condition = alltrue([
      for role in keys(var.vertex_models) :
      contains(["triage", "explainer", "author", "investigator", "reviewer"], role)
    ])
    error_message = "Each key of vertex_models must be a role: triage, explainer, author, investigator or reviewer."
  }

  validation {
    condition = alltrue([
      for model in values(var.vertex_models) : can(regex("^[a-z0-9][a-z0-9.-]{0,62}$", model))
    ])
    error_message = "Each model of vertex_models must be the ID of a Gemini model without google/, for example gemini-3.5-flash."
  }
}
