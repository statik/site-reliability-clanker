data "terraform_remote_state" "bootstrap" {
  backend = "gcs"

  config = {
    bucket = var.state_location
    prefix = "${var.env_name}/00-bootstrap"
  }
}

provider "google" {
  project = var.project_id
  region  = var.region

  default_labels = {
    clanker_env   = var.env_name
    clanker_layer = "10-network"
    clanker_ttl   = data.terraform_remote_state.bootstrap.outputs.clanker_ttl
  }
}

locals {
  # projects/<project>/global/networks/<name> and projects/<project>/regions/<region>/subnetworks/<name>
  network_parts = split("/", var.existing_network_id)
  subnet_parts  = split("/", var.existing_subnet_id)
}

data "google_compute_zones" "available" {
  region = var.region
  status = "UP"
}

# The layer uses the network and the subnet of the person and makes neither. It reads them,
# so that a wrong name stops the plan of this layer and not the apply of a layer above it.
data "google_compute_subnetwork" "existing" {
  project = local.subnet_parts[1]
  region  = local.subnet_parts[3]
  name    = local.subnet_parts[5]

  lifecycle {
    postcondition {
      condition     = endswith(self.network, "/${var.existing_network_id}")
      error_message = "existing_subnet_id is not a subnet of existing_network_id."
    }

    postcondition {
      condition     = self.region == var.region
      error_message = "existing_subnet_id is not in the region of the environment."
    }

    postcondition {
      condition = alltrue([
        for name in [var.pods_range_name, var.services_range_name] :
        contains([for range in self.secondary_ip_range : range.range_name], name)
      ])
      error_message = "existing_subnet_id has no secondary range pods_range_name or services_range_name. GKE takes the addresses of pods and services from them."
    }

    postcondition {
      condition     = self.private_ip_google_access
      error_message = "existing_subnet_id must have Private Google Access: the nodes have no external IP address."
    }
  }
}

# Cloud SQL and Filestore take their addresses from this range (private services access).
data "google_compute_global_address" "private_services" {
  project = local.network_parts[1]
  name    = var.private_services_range_name

  lifecycle {
    postcondition {
      condition     = self.purpose == "VPC_PEERING" && endswith(self.network, "/${var.existing_network_id}")
      error_message = "private_services_range_name must be a range for private services access (purpose VPC_PEERING) of existing_network_id."
    }
  }
}

# The internal passthrough load balancer of the gateway in 40-platform takes this address. It
# is internal: the environment has no external IP address.
resource "google_compute_address" "gateway" {
  name         = "clanker-${var.env_name}-gateway"
  region       = var.region
  address_type = "INTERNAL"
  subnetwork   = data.google_compute_subnetwork.existing.self_link
}
