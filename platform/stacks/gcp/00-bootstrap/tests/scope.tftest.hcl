# The scope of the agent identities (#385): the home of the control plane can share the
# project, so no agent identity may read or change a secret, a bucket, a key or a database
# of that home. Its names start with clanker-<env>-core. A mock provider cannot evaluate an
# IAM condition, so these runs take the names and the prefixes out of each rendered
# condition and test them against names of the home and of other environments. All names and
# IDs are fakes.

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
}

variables {
  project_id            = "test-project"
  env_name              = "test"
  state_bucket          = "test-state"
  broker_principal      = "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
  postgres_admin_secret = "clanker-test-postgres-admin"
  deny_guard            = true

  # Full resource names, as IAM Conditions see them, that no agent binding may match.
  foreign_names = [
    # The home of the control plane of this environment.
    "projects/test-project/instances/clanker-test-core",
    "projects/test-project/instances/clanker-test-core-pg-a1b2c3",
    "projects/test-project/instances/clanker-test-core-30-postgres-a1b2c3",
    "projects/_/buckets/clanker-test-core-state",
    "projects/_/buckets/clanker-test-core-state/objects/test/home.tfstate",
    "projects/000000000000/secrets/clanker-test-core-settings",
    "projects/000000000000/secrets/clanker-test-core-settings/versions/1",
    "projects/test-project/locations/us-central1/keyRings/clanker-test-core/cryptoKeys/settings",
    # Another environment in the same project, and its home.
    "projects/test-project/instances/clanker-test-x-30-postgres-a1b2c3",
    "projects/test-project/instances/clanker-test-x-core",
    "projects/_/buckets/test-state/objects/test-x/30-data/default.tfstate",
    "projects/_/buckets/test-state/objects/test-x/30-data/default.tflock",
  ]

  # Names of this environment that the agent identities must reach.
  own_names = [
    "projects/test-project/instances/clanker-test-30-postgres-a1b2c3",
    "projects/_/buckets/test-state",
    "projects/_/buckets/test-state/objects/test/30-data/default.tfstate",
  ]
}

run "no_project_role_reads_or_changes_a_secret_a_bucket_or_a_key" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  assert {
    condition = alltrue([
      for binding in concat(
        values(google_project_iam_member.project), values(google_project_iam_member.scoped),
      ) :
      !startswith(binding.role, "roles/secretmanager.") &&
      !startswith(binding.role, "roles/storage.") &&
      !startswith(binding.role, "roles/cloudkms.") &&
      (!startswith(binding.role, "roles/artifactregistry.") || binding.role == "roles/artifactregistry.reader") &&
      !contains(["roles/owner", "roles/editor", "roles/compute.networkAdmin", "roles/compute.loadBalancerAdmin"], binding.role)
    ])
    error_message = "No agent identity may have a Secret Manager, Cloud Storage or Cloud KMS role, write Artifact Registry, or change networks and load balancers on the whole project."
  }

  assert {
    condition = toset([
      for key, binding in google_project_iam_member.project : binding.role
      if startswith(key, "applier-10-network/")
      ]) == toset([
      "roles/compute.networkUser", "roles/compute.viewer",
      "projects/test-project/roles/clanker_test_address_labels",
    ])
    error_message = "applier-10-network may only read and make an internal address in the existing subnet, and set its labels with the custom role."
  }

  assert {
    condition = alltrue([
      for binding in google_secret_manager_secret_iam_member.postgres_admin :
      binding.secret_id == "clanker-test-postgres-admin"
    ])
    error_message = "The agent identities may have a Secret Manager role only on the database secret of this environment."
  }

  assert {
    condition = toset(keys(google_secret_manager_secret_iam_member.postgres_admin)) == toset([
      "planner/roles/secretmanager.secretAccessor",
      "planner/roles/secretmanager.viewer",
      "applier-30-data/roles/secretmanager.secretAccessor",
      "applier-30-data/roles/secretmanager.secretVersionManager",
      "applier-30-data/roles/secretmanager.viewer",
      "applier-40-platform/roles/secretmanager.secretAccessor",
      "applier-40-platform/roles/secretmanager.viewer",
    ])
    error_message = "Only the planner, 30-data (writes) and 40-platform (reads) may use the database secret."
  }

  assert {
    condition = alltrue([
      for binding in google_storage_bucket_iam_member.state : binding.bucket == "test-state"
    ])
    error_message = "The agent identities may have a Cloud Storage role only on the state bucket."
  }
}

run "no_condition_matches_a_name_of_the_home_or_of_another_environment" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  # Each startsWith("…") prefix and each == "…" name of every condition of an agent binding.
  assert {
    condition = alltrue(flatten([
      for expression in concat(
        [for binding in google_project_iam_member.scoped : binding.condition[0].expression],
        [for binding in google_storage_bucket_iam_member.state : binding.condition[0].expression],
        ) : [
        for name in var.foreign_names : alltrue(concat(
          [for prefix in flatten(regexall("startsWith\\(\"([^\"]+)\"\\)", expression)) : !startswith(name, prefix)],
          [for equal in flatten(regexall("resource\\.name == \"([^\"]+)\"", expression)) : name != equal],
        ))
      ]
    ]))
    error_message = "An agent condition matches a name of the home of the control plane or of another environment."
  }

  # The same test, turned around: it finds the prefixes and the names it looks for.
  assert {
    condition = alltrue([
      for name in var.own_names : anytrue(flatten([
        for expression in concat(
          [for binding in google_project_iam_member.scoped : binding.condition[0].expression],
          [for binding in google_storage_bucket_iam_member.state : binding.condition[0].expression],
          ) : concat(
          [for prefix in flatten(regexall("startsWith\\(\"([^\"]+)\"\\)", expression)) : startswith(name, prefix)],
          [for equal in flatten(regexall("resource\\.name == \"([^\"]+)\"", expression)) : name == equal],
        )
      ]))
    ])
    error_message = "The agent conditions must match the names of this environment."
  }
}

run "conditions_are_exactly_these" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  assert {
    condition = (
      google_project_iam_member.scoped["applier-30-data/roles/cloudsql.admin"].condition[0].expression ==
      "resource.name.startsWith(\"projects/test-project/instances/clanker-test-30-\")"
    )
    error_message = "applier-30-data must have cloudsql.admin only on the instances clanker-test-30-*."
  }

  # The tests above read only the names and the prefixes of a condition. A clause on the type
  # of the resource could match every resource of a type, such as the project.
  assert {
    condition = alltrue([
      for expression in concat(
        [for binding in google_project_iam_member.scoped : binding.condition[0].expression],
        [for binding in google_storage_bucket_iam_member.state : binding.condition[0].expression],
      ) : !strcontains(expression, "resource.type") && !strcontains(expression, "!=")
    ])
    error_message = "An agent condition must test names only: no clause on the type of a resource and no negation."
  }

  assert {
    condition = toset(keys(google_project_iam_member.scoped)) == toset([
      "applier-30-data/roles/cloudsql.admin",
    ])
    error_message = "The only role with a name condition must be cloudsql.admin of applier-30-data."
  }

  assert {
    condition = alltrue([
      for key, binding in google_storage_bucket_iam_member.state :
      binding.condition[0].expression == (
        key == "planner/lock"
        ? "resource.name.startsWith(\"projects/_/buckets/test-state/objects/test/\") && resource.name.endsWith(\".tflock\")"
        : "resource.name == \"projects/_/buckets/test-state\" || resource.name.startsWith(\"projects/_/buckets/test-state/objects/test/\")"
      )
    ])
    error_message = "The state bindings must reach only the state of this environment, and the planner may write only the lock files."
  }

  assert {
    condition = (
      google_storage_bucket_iam_member.state["planner/read"].role == "roles/storage.objectViewer" &&
      google_storage_bucket_iam_member.state["planner/lock"].role == "roles/storage.objectUser"
    )
    error_message = "The planner must read the state and write only its locks."
  }
}

run "the_state_bucket_cannot_be_a_bucket_of_the_home" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    state_bucket = "clanker-test-core-state"
  }

  expect_failures = [google_storage_bucket_iam_member.state]
}
