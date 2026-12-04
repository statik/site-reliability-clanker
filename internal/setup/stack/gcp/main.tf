# Each call of the provider names the project as its quota project, so that the APIs of the
# project answer a person's own sign-in: some APIs, such as Certificate Manager, refuse a
# user's credentials without a quota project.
provider "google" {
  project               = var.project_id
  region                = var.region
  user_project_override = true
  billing_project       = var.project_id

  default_labels = local.labels
}

# The stack uses the network and the subnet of the person and changes neither. It reads the
# subnet, so that a wrong name stops the plan.
data "google_compute_subnetwork" "this" {
  project = local.subnet_parts[1]
  region  = local.subnet_parts[3]
  name    = local.subnet_parts[5]

  lifecycle {
    postcondition {
      condition     = endswith(self.network, "/${var.network}")
      error_message = "subnet is not a subnet of network."
    }

    postcondition {
      condition     = self.region == var.region
      error_message = "subnet is not in the region of the environment."
    }

    postcondition {
      condition     = self.private_ip_google_access
      error_message = "subnet must have Private Google Access: nothing of the home has an external IP address, and the core reaches the Google APIs through it."
    }
  }
}

# The VM of Keycloak and its disk are in the first zone of the region, in the order of the
# names.
data "google_compute_zones" "this" {
  region = var.region
}

locals {
  zone = sort(data.google_compute_zones.this.names)[0]

  # Every name of the home starts with clanker-<env>-core. No agent identity of 00-bootstrap
  # can read or change a resource with such a name (platform/stacks/gcp/README.md, Scope).
  name = "clanker-${var.env_name}-core"

  # clanker_layer tells the home from the layers 00 to 50, which carry the name of their
  # layer. The guard of the installer and the proof of the removal read clanker_env.
  labels = { clanker_env = var.env_name, clanker_layer = "home" }

  # projects/<project>/regions/<region>/subnetworks/<name>
  subnet_parts = split("/", var.subnet)

  core_host = "src-${var.env_name}.${var.dns_domain}"
  idp_host  = "src-${var.env_name}-idp.${var.dns_domain}"

  # No value names an instance address: people, Keycloak and the collector reach the core
  # by its name on the load balancer.
  core_url = "https://${local.core_host}"
  idp_url  = "https://${local.idp_host}"

  core_port     = 7070
  keycloak_port = 8080
  # The relay port of the core (internal/tcprelay), which the IAP tunnel of the desktop app
  # reaches.
  relay_port = 8443
}
