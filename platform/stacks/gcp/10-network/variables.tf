variable "env_name" {
  description = "Environment name, for example gcp-sandbox. 00-bootstrap gives the rule."
  type        = string

  validation {
    condition = (
      can(regex("^[a-z][a-z0-9-]{1,11}[a-z0-9]$", var.env_name)) &&
      !can(regex("(^|-)(core|[0-9]{2})(-|$)", var.env_name))
    )
    error_message = "env_name must be 3 to 13 lowercase letters, digits or hyphens, start with a letter, not end with a hyphen, and have no part between hyphens that is core or two digits."
  }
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

variable "network_cidr" {
  description = <<-EOT
    Not used on Google Cloud: the layer uses the existing network of the person. The variable
    is declared because platform/CONTRACT.md lists it.
  EOT
  type        = string
  default     = ""
}

variable "zone_count" {
  description = "Number of zones to use. 1 gives a zonal cluster in layer 20-cluster."
  type        = number

  validation {
    condition     = contains([1, 2, 3], var.zone_count)
    error_message = "zone_count must be 1, 2 or 3."
  }
}

variable "existing_network_id" {
  description = <<-EOT
    The VPC network of the person, as projects/<project>/global/networks/<name>. The layer
    makes no network, subnet, router, NAT gateway or external IP address.
  EOT
  type        = string

  validation {
    condition = can(regex(
      "^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/global/networks/[a-z]([-a-z0-9]{0,61}[a-z0-9])?$",
      var.existing_network_id,
    ))
    error_message = "existing_network_id must be projects/<project>/global/networks/<name>."
  }
}

variable "existing_subnet_id" {
  description = <<-EOT
    A subnet of existing_network_id in the region, as
    projects/<project>/regions/<region>/subnetworks/<name>, for the nodes and the internal
    load balancer. It needs Private Google Access and the secondary ranges pods_range_name and
    services_range_name.
  EOT
  type        = string

  validation {
    condition = can(regex(
      "^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/regions/[a-z0-9-]+/subnetworks/[a-z]([-a-z0-9]{0,61}[a-z0-9])?$",
      var.existing_subnet_id,
    ))
    error_message = "existing_subnet_id must be projects/<project>/regions/<region>/subnetworks/<name>."
  }
}

variable "pods_range_name" {
  description = "Name of the secondary range of existing_subnet_id for the pods."
  type        = string
}

variable "services_range_name" {
  description = "Name of the secondary range of existing_subnet_id for the Kubernetes services."
  type        = string
}

variable "private_services_range_name" {
  description = <<-EOT
    Name of the global address range of existing_network_id for private services access
    (purpose VPC_PEERING), with its connection to servicenetworking.googleapis.com. Cloud SQL
    and Filestore take their addresses from it.
  EOT
  type        = string
}

variable "image_registry" {
  description = <<-EOT
    Registry host and path prefix of the Paperboat images, for example the Artifact Registry
    repository that the installer makes. A Paperboat image is <image_registry>/paperboat:<version>.
  EOT
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)*$", var.image_registry))
    error_message = "image_registry must be a host and optional path, no scheme, no trailing /."
  }
}
