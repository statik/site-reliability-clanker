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

  # The layers that have an applier.
  layers = ["10-network", "20-cluster", "30-data", "40-platform", "50-app"]

  # The permissions of each predefined role.
  role_permissions = yamldecode(file("../role-permissions.yaml")).roles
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
    condition = toset(keys(google_storage_bucket_iam_member.state)) == toset(concat(
      ["planner/read", "planner/lock"],
      [for layer in var.layers : "applier-${layer}/read"],
      [for layer in var.layers : "applier-${layer}/write"],
    ))
    error_message = "The state bindings must be the read and the lock of the planner, and the read and the write of each applier."
  }

  assert {
    condition = alltrue([
      for key in concat(["planner/read"], [for layer in var.layers : "applier-${layer}/read"]) :
      google_storage_bucket_iam_member.state[key].role == "roles/storage.objectViewer" &&
      google_storage_bucket_iam_member.state[key].condition[0].expression ==
      "resource.name == \"projects/_/buckets/test-state\" || resource.name.startsWith(\"projects/_/buckets/test-state/objects/test/\")"
    ])
    error_message = "The planner and each applier must read the bucket and the state of this environment only, with objectViewer."
  }

  assert {
    condition = (
      google_storage_bucket_iam_member.state["planner/lock"].role == "roles/storage.objectUser" &&
      google_storage_bucket_iam_member.state["planner/lock"].condition[0].expression ==
      "resource.name.startsWith(\"projects/_/buckets/test-state/objects/test/\") && resource.name.endsWith(\".tflock\")"
    )
    error_message = "The planner may write only the lock files of this environment."
  }

  assert {
    condition = alltrue([
      for layer in var.layers :
      google_storage_bucket_iam_member.state["applier-${layer}/write"].role == "roles/storage.objectUser" &&
      google_storage_bucket_iam_member.state["applier-${layer}/write"].condition[0].expression ==
      "resource.name.startsWith(\"projects/_/buckets/test-state/objects/test/${layer}/\")"
    ])
    error_message = "applier-<layer> may write only the objects below <env>/<layer>/."
  }

  # Each condition of a role has its own title, so a reader of the bucket policy can tell the
  # conditions apart.
  assert {
    condition = alltrue([
      for role in toset([for binding in google_storage_bucket_iam_member.state : binding.role]) :
      length(toset([
        for binding in google_storage_bucket_iam_member.state : binding.condition[0].title
        if binding.role == role
        ])) == length(toset([
        for binding in google_storage_bucket_iam_member.state : binding.condition[0].expression
        if binding.role == role
      ]))
    ])
    error_message = "Each condition of a role on the state bucket must have its own title."
  }
}

# A mock provider cannot evaluate a condition. The write condition of each applier is one
# startsWith clause (see conditions_are_exactly_these), so this run tests its prefix against
# the objects of its layer, of the other layers and of other places.
run "each_applier_writes_only_the_state_of_its_own_layer" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  assert {
    condition = alltrue([
      for layer in var.layers : length(regexall(
        "startsWith\\(\"([^\"]+)\"\\)",
        google_storage_bucket_iam_member.state["applier-${layer}/write"].condition[0].expression,
      )) == 1
    ])
    error_message = "The write condition of each applier must have one prefix."
  }

  assert {
    condition = alltrue(flatten([
      for layer in var.layers : [
        for prefix in flatten(regexall(
          "startsWith\\(\"([^\"]+)\"\\)",
          google_storage_bucket_iam_member.state["applier-${layer}/write"].condition[0].expression,
          )) : [
          for object in ["default.tfstate", "default.tflock"] :
          startswith("projects/_/buckets/test-state/objects/test/${layer}/${object}", prefix)
        ]
      ]
    ]))
    error_message = "applier-<layer> must write <env>/<layer>/default.tfstate and <env>/<layer>/default.tflock."
  }

  assert {
    condition = alltrue(flatten([
      for layer in var.layers : [
        for prefix in flatten(regexall(
          "startsWith\\(\"([^\"]+)\"\\)",
          google_storage_bucket_iam_member.state["applier-${layer}/write"].condition[0].expression,
          )) : [
          for name in concat(
            [
              for other in concat(["00-bootstrap"], var.layers) :
              "projects/_/buckets/test-state/objects/test/${other}/default.tfstate" if other != layer
            ],
            [
              "projects/_/buckets/test-state",
              "projects/_/buckets/test-state/objects/test/default.tflock",
              "projects/_/buckets/test-state/objects/test/${layer}-x/default.tfstate",
              "projects/_/buckets/test-state/objects/${layer}/default.tfstate",
              "projects/_/buckets/test-state/objects/test-x/${layer}/default.tfstate",
              "projects/_/buckets/clanker-test-core-state/objects/test/${layer}/default.tfstate",
            ],
          ) : !startswith(name, prefix)
        ]
      ]
    ]))
    error_message = "applier-<layer> must not write the state of another layer, or an object outside <env>/<layer>/."
  }
}

# In the design of #388 the core starts a Cloud Run job for each job, and the runner proves
# its account with a Google ID token. An agent identity that could start a job, read an
# execution or mint an ID token could take a job that is not its own. Every binding of the
# module is here except the token binding of the control plane on each agent account, which
# grants to the control plane. A role that is not in the snapshot is the custom role.
run "no_agent_identity_can_run_a_job_or_mint_an_id_token" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  assert {
    condition = alltrue([
      for role in concat(
        [for binding in values(google_project_iam_member.project) : binding.role],
        [for binding in values(google_project_iam_member.scoped) : binding.role],
        [for binding in values(google_storage_bucket_iam_member.state) : binding.role],
        [for binding in values(google_secret_manager_secret_iam_member.postgres_admin) : binding.role],
        [google_service_account_iam_member.cluster_applier_uses_node.role],
        [for binding in values(google_project_iam_member.node) : binding.role],
      ) :
      !startswith(role, "roles/run.") &&
      role != "roles/iam.serviceAccountOpenIdTokenCreator" &&
      role != "roles/iam.serviceAccountTokenCreator" &&
      (
        role == "projects/test-project/roles/${google_project_iam_custom_role.address_labels.role_id}" ||
        contains(keys(var.role_permissions), role)
      )
    ])
    error_message = "No agent identity may have a Cloud Run or token creator role. Each predefined role must be in role-permissions.yaml."
  }

  # The permissions of each role, from the snapshot that `permaudit gcp-check` reads too.
  assert {
    condition = alltrue(flatten([
      for role in concat(
        [for binding in values(google_project_iam_member.project) : binding.role],
        [for binding in values(google_project_iam_member.scoped) : binding.role],
        [for binding in values(google_storage_bucket_iam_member.state) : binding.role],
        [for binding in values(google_secret_manager_secret_iam_member.postgres_admin) : binding.role],
        [google_service_account_iam_member.cluster_applier_uses_node.role],
        [for binding in values(google_project_iam_member.node) : binding.role],
        ) : [
        for permission in lookup(
          var.role_permissions, role, google_project_iam_custom_role.address_labels.permissions,
        ) :
        !startswith(permission, "run.jobs.run") &&
        permission != "run.executions.get" &&
        permission != "iam.serviceAccounts.getOpenIdToken"
      ]
    ]))
    error_message = "No agent identity may start a Cloud Run job, read an execution, or mint an ID token."
  }

  assert {
    condition = alltrue([
      for binding in google_service_account_iam_binding.broker_token_creator :
      binding.members == toset([var.broker_principal])
    ])
    error_message = "Only the control plane may mint a token for an agent identity."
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
