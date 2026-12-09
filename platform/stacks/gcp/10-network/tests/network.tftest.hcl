# 10-network on the existing network of the person (#386): it makes no network, subnet,
# router, NAT gateway or external address, only the internal address of the gateway. All
# names and IDs are fakes.

# The mock puts the subnet in the network test-network, with the secondary ranges pods and
# services and Private Google Access, and the range for private services access in the same
# network. The region of the subnet comes from existing_subnet_id.
mock_provider "google" {
  mock_data "google_compute_zones" {
    defaults = { names = ["us-central1-c", "us-central1-a", "us-central1-b"] }
  }

  mock_data "google_compute_subnetwork" {
    defaults = {
      network                  = "https://www.googleapis.com/compute/v1/projects/test-project/global/networks/test-network"
      self_link                = "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-central1/subnetworks/test-subnet"
      private_ip_google_access = true
      secondary_ip_range = [
        { range_name = "pods", ip_cidr_range = "10.64.0.0/14", reserved_internal_range = "" },
        { range_name = "services", ip_cidr_range = "10.68.0.0/20", reserved_internal_range = "" },
      ]
    }
  }

  mock_data "google_compute_global_address" {
    defaults = {
      purpose = "VPC_PEERING"
      network = "https://www.googleapis.com/compute/v1/projects/test-project/global/networks/test-network"
    }
  }

  mock_resource "google_compute_address" {
    defaults = { address = "10.20.0.50" }
  }
}

override_data {
  target = data.terraform_remote_state.bootstrap
  values = { outputs = { clanker_ttl = "72h" } }
}

variables {
  env_name                    = "test"
  state_location              = "test-state"
  project_id                  = "test-project"
  region                      = "us-central1"
  zone_count                  = 2
  existing_network_id         = "projects/test-project/global/networks/test-network"
  existing_subnet_id          = "projects/test-project/regions/us-central1/subnetworks/test-subnet"
  pods_range_name             = "pods"
  services_range_name         = "services"
  private_services_range_name = "test-private-services"
  image_registry              = "us-central1-docker.pkg.dev/test-project/test-images"
}

run "the_layer_passes_the_existing_network_on" {
  command = plan

  assert {
    condition = (
      output.network_id == "projects/test-project/global/networks/test-network" &&
      length(output.private_subnet_ids) == 1 &&
      output.private_subnet_ids[0] == "projects/test-project/regions/us-central1/subnetworks/test-subnet" &&
      length(output.public_subnet_ids) == 0
    )
    error_message = "The outputs must be the existing network and subnet, and no public subnet."
  }

  assert {
    condition = (
      output.pods_range_name == "pods" && output.services_range_name == "services" &&
      output.private_services_range_name == "test-private-services"
    )
    error_message = "The range names must pass through."
  }

  assert {
    condition     = output.image_registry == "us-central1-docker.pkg.dev/test-project/test-images"
    error_message = "image_registry must pass the input through."
  }

  assert {
    condition     = output.zones == tolist(["us-central1-a", "us-central1-b"])
    error_message = "zones must be the first zone_count zones of the region, in order."
  }
}

run "the_gateway_address_is_internal_in_the_existing_subnet" {
  command = plan

  assert {
    condition = (
      google_compute_address.gateway.name == "clanker-test-gateway" &&
      google_compute_address.gateway.address_type == "INTERNAL" &&
      google_compute_address.gateway.subnetwork == "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-central1/subnetworks/test-subnet"
    )
    error_message = "The address of the gateway must be internal, in the existing subnet, and named clanker-<env>-gateway."
  }

  assert {
    condition     = output.gateway_address == "10.20.0.50" && output.gateway_address_name == "clanker-test-gateway"
    error_message = "The outputs must give the address and the name of the address resource."
  }
}

run "a_subnet_and_a_range_of_another_network_are_refused" {
  command = plan

  variables {
    existing_network_id = "projects/test-project/global/networks/other-network"
  }

  expect_failures = [
    data.google_compute_subnetwork.existing,
    data.google_compute_global_address.private_services,
  ]
}

run "a_subnet_without_the_pods_range_is_refused" {
  command = plan

  variables {
    pods_range_name = "missing"
  }

  expect_failures = [data.google_compute_subnetwork.existing]
}

run "a_subnet_of_another_region_is_refused" {
  command = plan

  variables {
    region = "europe-west4"
  }

  expect_failures = [data.google_compute_subnetwork.existing]
}

run "a_range_that_is_not_for_private_services_access_is_refused" {
  command = plan

  override_data {
    target = data.google_compute_global_address.private_services
    values = {
      purpose = "GCE_ENDPOINT"
      network = "https://www.googleapis.com/compute/v1/projects/test-project/global/networks/test-network"
    }
  }

  expect_failures = [data.google_compute_global_address.private_services]
}

run "a_subnet_without_private_google_access_is_refused" {
  command = plan

  override_data {
    target = data.google_compute_subnetwork.existing
    values = {
      network                  = "https://www.googleapis.com/compute/v1/projects/test-project/global/networks/test-network"
      self_link                = "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-central1/subnetworks/test-subnet"
      private_ip_google_access = false
      secondary_ip_range = [
        { range_name = "pods", ip_cidr_range = "10.64.0.0/14", reserved_internal_range = "" },
        { range_name = "services", ip_cidr_range = "10.68.0.0/20", reserved_internal_range = "" },
      ]
    }
  }

  expect_failures = [data.google_compute_subnetwork.existing]
}

run "a_malformed_network_id_is_refused" {
  command = plan

  variables {
    existing_network_id = "test-network"
  }

  expect_failures = [var.existing_network_id]
}

run "a_registry_with_a_scheme_is_refused" {
  command = plan

  variables {
    image_registry = "https://registry.example.com"
  }

  expect_failures = [var.image_registry]
}
