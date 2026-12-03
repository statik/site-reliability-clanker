# The root of 00-bootstrap: the inputs, the secret and the backup bucket of 30-data, and the
# outputs. All names and IDs are fakes.

# The mock gives every service account the same fake email. A plan of a mock provider fills
# the computed attributes, and the IAM resources check their format.
mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "mock-account@test-project.iam.gserviceaccount.com"
      member = "serviceAccount:mock-account@test-project.iam.gserviceaccount.com"
      name   = "projects/test-project/serviceAccounts/mock-account@test-project.iam.gserviceaccount.com"
    }
  }

  mock_resource "google_secret_manager_secret" {
    defaults = { id = "projects/test-project/secrets/clanker-test-postgres-admin" }
  }
}

variables {
  env_name         = "test"
  state_location   = "test-state"
  broker_principal = "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
  ttl_hours        = 72
  project_id       = "test-project"
  region           = "us-central1"
}

run "the_layer_makes_the_secret_and_the_backup_bucket_of_30_data" {
  command = plan

  assert {
    condition = (
      google_secret_manager_secret.postgres_admin.secret_id == "clanker-test-postgres-admin" &&
      google_secret_manager_secret.postgres_admin.replication[0].user_managed[0].replicas[0].location == "us-central1"
    )
    error_message = "The database secret must be clanker-<env>-postgres-admin, kept in the region."
  }

  assert {
    condition     = output.postgres_admin_secret == "projects/test-project/secrets/clanker-test-postgres-admin"
    error_message = "The output postgres_admin_secret must be the ID of the secret."
  }

  assert {
    condition     = output.backup_bucket == "test-project-test-backup"
    error_message = "The output backup_bucket must be <project>-<env>-backup."
  }

  assert {
    condition     = output.deny_guard == true && output.permission_guard != ""
    error_message = "deny_guard must be on by default, and permission_guard the ID of the deny policy."
  }
}

run "without_the_deny_guard_permission_guard_is_empty" {
  command = plan

  variables {
    deny_guard = false
  }

  expect_failures = [check.deny_guard]

  assert {
    condition     = output.deny_guard == false && output.permission_guard == ""
    error_message = "Without deny_guard the outputs must say that no deny policy covers the agent identities."
  }
}

run "an_env_name_of_14_characters_is_refused" {
  command = plan

  variables {
    env_name = "abcdefghij-lmn"
  }

  expect_failures = [var.env_name]
}

run "an_env_name_with_a_part_core_is_refused" {
  command = plan

  variables {
    env_name = "core"
  }

  expect_failures = [var.env_name]
}
