# The gateway of 40-platform on Google Cloud (#386): the Envoy Service gets an internal
# passthrough load balancer with the internal address that 10-network reserved. The
# environment has no external IP address. All names and IDs are fakes.

mock_provider "google" {}
mock_provider "kubernetes" {}
mock_provider "helm" {}
mock_provider "random" {}

override_data {
  target = data.terraform_remote_state.network
  values = {
    outputs = {
      gateway_address      = "10.20.0.50"
      gateway_address_name = "clanker-test-gateway"
    }
  }
}

override_data {
  target = data.terraform_remote_state.cluster
  values = {
    outputs = {
      cluster_endpoint       = "https://192.0.2.10"
      cluster_ca_certificate = "test-ca"
    }
  }
}

override_data {
  target = data.terraform_remote_state.data
  values = {
    outputs = {
      postgres_host             = "10.30.0.5"
      postgres_port             = 5432
      postgres_sslmode          = "require"
      postgres_admin_secret_ref = "projects/test-project/secrets/clanker-test-postgres-admin"
      rwx_storage_class         = "clanker-rwx"
      shared_fs_capacity_gb     = 1024
    }
  }
}

variables {
  env_name       = "test"
  state_location = "test-state"
  project_id     = "test-project"
  region         = "us-central1"
  packs          = ["paperboat"]
}

run "the_gateway_has_an_internal_load_balancer_on_the_reserved_address" {
  command = plan

  assert {
    condition = local.service_annotations == {
      "networking.gke.io/load-balancer-type"         = "Internal"
      "networking.gke.io/load-balancer-ip-addresses" = "clanker-test-gateway"
    }
    error_message = "The Envoy Service must get an internal load balancer with the address that 10-network reserved."
  }

  assert {
    condition     = output.public_address == "10.20.0.50"
    error_message = "public_address must be the internal address of the gateway."
  }
}
