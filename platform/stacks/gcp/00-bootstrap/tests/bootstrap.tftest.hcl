# The root of 00-bootstrap: the inputs, the secret and the backup bucket of 30-data, the
# versions that the buckets keep, and the outputs. All names and IDs are fakes.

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

run "the_outputs_name_the_bucket_the_project_and_the_region_of_the_other_layers" {
  command = plan

  assert {
    condition     = output.state_backend == { bucket = "test-state" }
    error_message = "The output state_backend must hold only the bucket: the job adds prefix = <env>/<layer>."
  }

  assert {
    condition     = output.project_id == "test-project" && output.region == "us-central1"
    error_message = "The outputs project_id and region must be the project and the region of the layer."
  }
}

# Cloud Storage counts the live version among the newer versions of a noncurrent one, so a
# rule on 21 newer versions keeps the live state and its 20 newest noncurrent versions.
run "the_state_bucket_keeps_the_20_newest_noncurrent_versions" {
  command = plan

  assert {
    condition = (
      length(module.state_bucket.lifecycle_rule) == 1 &&
      one(module.state_bucket.lifecycle_rule[0].condition).with_state == "ARCHIVED" &&
      one(module.state_bucket.lifecycle_rule[0].condition).num_newer_versions == 21 &&
      one(module.state_bucket.lifecycle_rule[0].action).type == "Delete"
    )
    error_message = "The state bucket must delete a noncurrent version that has 21 newer versions, and nothing else."
  }

  assert {
    condition = (
      length(module.evidence_bucket.lifecycle_rule) == 0 &&
      length(module.backup_bucket.lifecycle_rule) == 0
    )
    error_message = "The evidence and backup buckets must keep every version: only the state bucket has a lifecycle rule."
  }
}

# The destroy of 00-bootstrap runs after the layers above it, whose empty states stay in the
# state bucket.
run "with_a_ttl_the_destroy_deletes_the_objects_of_the_buckets" {
  command = plan

  assert {
    condition = (
      module.state_bucket.force_destroy &&
      module.evidence_bucket.force_destroy &&
      module.backup_bucket.force_destroy
    )
    error_message = "With a TTL the destroy must delete the objects of the state, evidence and backup buckets."
  }
}

run "without_a_ttl_the_buckets_keep_their_objects" {
  command = plan

  variables {
    ttl_hours = 0
  }

  assert {
    condition = (
      !module.state_bucket.force_destroy &&
      !module.evidence_bucket.force_destroy &&
      !module.backup_bucket.force_destroy
    )
    error_message = "With no TTL no bucket may delete its objects in a destroy."
  }
}

run "the_bucket_module_keeps_20_noncurrent_versions_by_default" {
  command = plan

  module {
    source = "../../../modules/gcp/object-storage"
  }

  variables {
    name     = "test-state"
    location = "us-central1"
  }

  assert {
    condition = (
      length(google_storage_bucket.this.lifecycle_rule) == 1 &&
      one(google_storage_bucket.this.lifecycle_rule[0].condition).num_newer_versions == 21 &&
      one(google_storage_bucket.this.lifecycle_rule[0].condition).with_state == "ARCHIVED" &&
      one(google_storage_bucket.this.lifecycle_rule[0].action).type == "Delete" &&
      one(google_storage_bucket.this.versioning).enabled
    )
    error_message = "By default the bucket must keep versions, and delete a noncurrent version that has 21 newer versions."
  }
}

run "the_bucket_module_keeps_every_version_without_a_number" {
  command = plan

  module {
    source = "../../../modules/gcp/object-storage"
  }

  variables {
    name                = "test-evidence"
    location            = "us-central1"
    noncurrent_versions = null
  }

  assert {
    condition = (
      length(google_storage_bucket.this.lifecycle_rule) == 0 &&
      one(google_storage_bucket.this.versioning).enabled
    )
    error_message = "With noncurrent_versions = null the bucket must keep versions and have no lifecycle rule."
  }
}

run "a_bucket_that_keeps_no_noncurrent_version_is_refused" {
  command = plan

  module {
    source = "../../../modules/gcp/object-storage"
  }

  variables {
    name                = "test-state"
    location            = "us-central1"
    noncurrent_versions = 0
  }

  expect_failures = [var.noncurrent_versions]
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
