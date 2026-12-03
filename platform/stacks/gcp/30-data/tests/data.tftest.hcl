# 30-data in the scope of its applier (#385): the Cloud SQL instance has a name that the
# condition of applier-30-data matches, and the secret and the backup bucket are those of
# 00-bootstrap. All names and IDs are fakes.

mock_provider "google" {
  mock_resource "google_filestore_instance" {
    defaults = {
      networks = {
        ip_addresses = ["192.0.2.20"]
      }
    }
  }
}

mock_provider "kubernetes" {}
mock_provider "random" {}

override_data {
  target = data.terraform_remote_state.bootstrap
  values = {
    outputs = {
      clanker_ttl           = "72h"
      backup_bucket         = "test-project-test-backup"
      postgres_admin_secret = "projects/test-project/secrets/clanker-test-postgres-admin"
    }
  }
}

override_data {
  target = data.terraform_remote_state.network
  values = {
    outputs = {
      network_id                  = "projects/test-project/global/networks/test-network"
      zones                       = ["us-central1-a"]
      private_services_range_name = "test-private-services"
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

variables {
  env_name              = "test"
  state_location        = "test-state"
  project_id            = "test-project"
  region                = "us-central1"
  postgres_version      = "17.5"
  postgres_storage_gb   = 10
  shared_fs_capacity_gb = 1024
  backup_retention_days = 7
  deletion_protection   = false
}

run "the_instance_name_is_in_the_scope_of_the_applier" {
  command = plan

  # The condition of applier-30-data in modules/gcp/agent-identities matches the prefix
  # clanker-<env>-30-.
  assert {
    condition     = startswith(module.postgres.instance_name, "clanker-test-30-")
    error_message = "The Cloud SQL instance must be named clanker-<env>-30-*, or its applier cannot change it."
  }

  assert {
    condition     = output.postgres_admin_secret_ref == "projects/test-project/secrets/clanker-test-postgres-admin"
    error_message = "postgres_admin_secret_ref must be the secret that 00-bootstrap made."
  }

  assert {
    condition     = output.backup_bucket == "test-project-test-backup"
    error_message = "backup_bucket must be the bucket that 00-bootstrap made."
  }
}

run "an_env_name_of_14_characters_is_refused" {
  command = plan

  variables {
    env_name = "abcdefghij-lmn"
  }

  expect_failures = [var.env_name]
}
