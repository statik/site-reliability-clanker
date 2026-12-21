variable "env_name" {
  description = "Environment name. The same name as in 00-bootstrap, for example prod."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,22}[a-z0-9]$", var.env_name))
    error_message = "env_name must be 3 to 24 lowercase letters, digits or hyphens."
  }
}

variable "region" {
  description = "AWS region of the environment."
  type        = string
}

variable "vpc_id" {
  description = "ID of the existing VPC. This stack changes nothing in it."
  type        = string

  validation {
    condition     = can(regex("^vpc-[0-9a-f]+$", var.vpc_id))
    error_message = "vpc_id must be the ID of a VPC."
  }
}

variable "private_subnet_ids" {
  description = "Private subnets of the VPC with a route to a NAT gateway, in two zones or more."
  type        = list(string)

  validation {
    condition     = length(var.private_subnet_ids) >= 2
    error_message = "private_subnet_ids must name two subnets or more, in two zones."
  }

  validation {
    condition = alltrue([
      for id in var.private_subnet_ids : can(regex("^subnet-[0-9a-f]+$", id))
    ])
    error_message = "Each item of private_subnet_ids must be the ID of a subnet."
  }
}

variable "router_security_group_id" {
  description = <<-EOT
    Optional. The security group of a router in the VPC, such as a Tailscale subnet router,
    that people come through. The load balancer then admits it. Default null: no such rule.
  EOT
  type        = string
  default     = null

  validation {
    condition = (
      var.router_security_group_id == null ||
      can(regex("^sg-[0-9a-f]+$", var.router_security_group_id))
    )
    error_message = "router_security_group_id must be the ID of a security group, or null."
  }
}

variable "access_cidrs" {
  description = <<-EOT
    Optional. IPv4 address ranges outside the VPC that people reach the load balancer from,
    for example the range of a VPN or of a peered network. The load balancer always admits
    the address ranges of the VPC.
  EOT
  type        = list(string)
  default     = []
  nullable    = false

  validation {
    condition = alltrue([
      for cidr in var.access_cidrs :
      can(cidrhost(cidr, 0)) && !strcontains(cidr, ":") && cidrsubnet(cidr, 0, 0) == cidr
    ])
    error_message = "Each item of access_cidrs must be an IPv4 address range such as 10.8.0.0/16, with no host bits."
  }
}

variable "zone_id" {
  description = "ID of the existing public Route 53 zone for the names of the core and of Keycloak."
  type        = string
}

variable "required_tags" {
  description = <<-EOT
    Tags that the organization requires on each resource, for example on the request of
    ec2:RunInstances. They go on every resource and on the instance and volume of the core.
    Use {} when the account requires none.
  EOT
  type        = map(string)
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

variable "core_instance_type" {
  description = "Instance type of the core. It must match the architecture of the image."
  type        = string
  default     = "t4g.small"
}

variable "database_instance_class" {
  description = <<-EOT
    The class of the database of the core: db.t4g.micro for a test environment, or
    db.t4g.small for production. RDS changes the class in place, and the database is away
    for a few minutes.
  EOT
  type        = string
  default     = "db.t4g.micro"

  validation {
    condition     = contains(["db.t4g.micro", "db.t4g.small"], var.database_instance_class)
    error_message = "database_instance_class must be db.t4g.micro or db.t4g.small."
  }
}

variable "database_multi_az" {
  description = <<-EOT
    A standby database in a second zone (Multi-AZ), which takes over when the database or
    its zone fails. It about doubles the price of the database. RDS adds or removes it
    online.
  EOT
  type        = bool
  default     = false
  nullable    = false
}

variable "database_backup_days" {
  description = <<-EOT
    The days that RDS keeps the automatic backups of the database, 7 to 35. The database
    can go back to any second of them.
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

variable "runner_image_digest" {
  description = <<-EOT
    Phase 2. Digest of the runner image in the repository that this stack creates, for
    example sha256:<64 hex digits>. Without it there is no task definition for the runners.
  EOT
  type        = string
  default     = null

  validation {
    condition = (
      var.runner_image_digest == null ||
      can(regex("^sha256:[0-9a-f]{64}$", var.runner_image_digest))
    )
    error_message = "runner_image_digest must be sha256: and 64 hexadecimal digits."
  }
}

variable "runner_image_tag" {
  description = <<-EOT
    Phase 2. The tag of the runner image of runner_image_digest: its release. The lifecycle
    policy of the runner repository never expires the image with this tag. Default null: the
    policy has no such rule.
  EOT
  type        = string
  default     = null

  validation {
    condition = (
      var.runner_image_tag == null ||
      can(regex("^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$", var.runner_image_tag))
    )
    error_message = "runner_image_tag must be a release: letters, digits, dots, underscores, hyphens."
  }
}

variable "runner_releases_kept" {
  description = <<-EOT
    The runner images of this many releases stay in the runner repository: the tagged images
    pushed last. 2 or more, so that the release that runs and the one before it stay for a
    rollback.
  EOT
  type        = number
  default     = 5

  validation {
    condition = (
      var.runner_releases_kept >= 2 && floor(var.runner_releases_kept) == var.runner_releases_kept
    )
    error_message = "runner_releases_kept must be a whole number of 2 or more."
  }
}

variable "core_image_id" {
  description = <<-EOT
    Phase 2. ID of the Nanos image (AMI) of the core. Without it there is no instance. It
    needs runner_image_digest.
  EOT
  type        = string
  default     = null

  validation {
    condition     = var.core_image_id == null || can(regex("^ami-[0-9a-f]+$", var.core_image_id))
    error_message = "core_image_id must be the ID of an image."
  }
}

variable "core_launch_template_version" {
  description = <<-EOT
    The version of the launch template of the core that its group keeps, or null for the
    latest version. Phase 1 of a run on an installation that exists sets the version that
    the group runs: a change of the launch template in phase 1, such as new user data or
    new tags, then starts no instance refresh. Phase 2 leaves it null, so the group replaces
    the core once, with the new image and the new launch template together.
  EOT
  type        = string
  default     = null

  validation {
    condition = (
      var.core_launch_template_version == null ||
      can(regex("^[1-9][0-9]*$", var.core_launch_template_version))
    )
    error_message = "core_launch_template_version must be the number of a version."
  }
}

variable "application_name" {
  description = <<-EOT
    Name of the application pack. Its images are <image_registry>/<application_name>, in a
    repository of this stack. The installer gives the name of the pack of its checkout.
  EOT
  type        = string
  default     = "paperboat"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{0,39}$", var.application_name))
    error_message = "application_name must be lowercase letters, digits and hyphens."
  }
}

variable "t3_approvers" {
  description = <<-EOT
    The number of people who must approve a high-risk (T3) change: 1 or 2. It becomes the
    parameter CLANKER_T3_APPROVERS, which the core writes into its runbooks repository at
    its first start; after that start the repository rules. null: no parameter, and the
    core keeps the number of its source files, 2. The installer always gives a number.
  EOT
  type        = number
  default     = null

  validation {
    condition     = var.t3_approvers == null || contains([1, 2], coalesce(var.t3_approvers, 0))
    error_message = "t3_approvers must be 1 or 2."
  }
}

variable "model_api_key" {
  description = <<-EOT
    OpenRouter API key of the core: the parameter OPENROUTER_API_KEY. null: no parameter, and
    the core answers with recorded responses instead of a hosted model.
  EOT
  type        = string
  default     = null
  sensitive   = true
}

variable "connect_license_key" {
  description = <<-EOT
    Licence key of Posit Connect, for the packs connect and connect-vm: the parameters
    CLANKER_PACK_CONNECT_LICENSE_KEY and CLANKER_PACK_CONNECT_VM_LICENSE_KEY. The state of
    this stack holds it. null: no parameter, and a person gives the licence.
  EOT
  type        = string
  default     = null
  sensitive   = true
}

variable "bedrock_models" {
  description = <<-EOT
    The inference profile of Amazon Bedrock for each role of the agent: triage, explainer,
    author, investigator and reviewer, for example us.anthropic.claude-sonnet-5-5. The core
    calls Bedrock in this account and region with the role of its instance, and needs no
    model_api_key. null: the core does not use Bedrock.
  EOT
  type        = map(string)
  default     = null

  validation {
    condition = var.bedrock_models == null || (
      try(toset(keys(var.bedrock_models)), null) ==
      toset(["triage", "explainer", "author", "investigator", "reviewer"])
    )
    error_message = "bedrock_models must name a model for triage, explainer, author, investigator and reviewer."
  }

  validation {
    condition = var.bedrock_models == null || alltrue([
      for model in values(var.bedrock_models) :
      can(regex("^[a-z]+\\.[a-z0-9-]+\\.[A-Za-z0-9.:-]+$", model))
    ])
    error_message = "Each model of bedrock_models must be the ID of a system inference profile, for example us.anthropic.claude-sonnet-5-5."
  }

  validation {
    condition     = var.bedrock_models == null || nonsensitive(var.model_api_key == null)
    error_message = "Give bedrock_models or model_api_key, not both."
  }
}
