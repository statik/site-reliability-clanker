# The service accounts of the agent identities (#386): names with the environment, a token
# that only the control plane mints for each job, and the optional IAM deny policy. All names
# and IDs are fakes.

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
}

run "account_ids_carry_the_environment_and_fit_at_the_longest_name" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    env_name = "abcdefghij-lm"
  }

  assert {
    condition = toset(keys(google_service_account.agent)) == toset([
      "observer", "planner", "debugger", "applier-10-network", "applier-20-cluster",
      "applier-30-data", "applier-40-platform", "applier-50-app",
    ])
    error_message = "The agent identities must be the keys of the output identities in platform/CONTRACT.md."
  }

  assert {
    condition = alltrue([
      for id in concat(
        [for account in google_service_account.agent : account.account_id],
        [google_service_account.node.account_id],
      ) :
      length(id) >= 6 && length(id) <= 30 && can(regex("^[a-z]([-a-z0-9]*[a-z0-9])$", id)) &&
      startswith(id, "clanker-abcdefghij-lm-")
    ])
    error_message = "Each account ID must be clanker-<env>-<role>, 6 to 30 characters, at the longest env_name."
  }

  assert {
    condition = (
      google_service_account.agent["applier-30-data"].account_id == "clanker-abcdefghij-lm-apply-30" &&
      google_service_account.node.account_id == "clanker-abcdefghij-lm-node"
    )
    error_message = "The applier of a layer must be clanker-<env>-apply-<number>, and the nodes clanker-<env>-node."
  }
}

run "an_env_name_of_14_characters_is_refused" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    env_name = "abcdefghij-lmn"
  }

  expect_failures = [var.env_name]
}

# A part "core" or a part of two digits could make the prefix clanker-<env>-30- of one
# environment match a name of another environment or of a home of the control plane.
run "an_env_name_with_a_part_core_is_refused" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    env_name = "test-core"
  }

  expect_failures = [var.env_name]
}

run "an_env_name_with_a_part_of_two_digits_is_refused" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    env_name = "test-30-x"
  }

  expect_failures = [var.env_name]
}

run "only_the_control_plane_mints_tokens_and_no_binding_has_a_time_window" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  assert {
    condition = (
      toset(keys(google_service_account_iam_binding.broker_token_creator)) ==
      toset(keys(google_service_account.agent))
    )
    error_message = "Each agent identity needs the token binding of the control plane."
  }

  assert {
    condition = alltrue([
      for binding in google_service_account_iam_binding.broker_token_creator :
      binding.role == "roles/iam.serviceAccountTokenCreator" &&
      binding.members == toset(["serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"])
    ])
    error_message = "Only the service account of the control plane may mint tokens for an agent identity."
  }

  assert {
    condition     = google_service_account_iam_member.cluster_applier_uses_node.role == "roles/iam.serviceAccountUser"
    error_message = "applier-20-cluster may attach the node account to the nodes, and not mint its tokens."
  }

  assert {
    condition = alltrue([
      for expression in concat(
        [for binding in google_project_iam_member.scoped : binding.condition[0].expression],
        [for binding in google_storage_bucket_iam_member.state : binding.condition[0].expression],
      ) : !strcontains(expression, "request.time")
    ])
    error_message = "No binding may depend on a time window: the control plane mints a token for each job."
  }

  assert {
    condition = alltrue([
      for binding in concat(
        values(google_project_iam_member.project),
        values(google_secret_manager_secret_iam_member.postgres_admin),
      ) : length(binding.condition) == 0
    ])
    error_message = "The roles of the agent identities must be usable without a window."
  }
}

run "a_broker_that_is_not_a_service_account_is_refused" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    broker_principal = "user:someone@example.com"
  }

  expect_failures = [var.broker_principal]
}

run "an_empty_broker_is_refused" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    broker_principal = ""
  }

  expect_failures = [var.broker_principal]
}

run "an_agent_identity_cannot_be_the_broker" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    broker_principal = "serviceAccount:clanker-test-apply-30@test-project.iam.gserviceaccount.com"
  }

  expect_failures = [google_service_account_iam_binding.broker_token_creator]
}

run "the_deny_guard_is_on_by_default_in_its_environment" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  assert {
    condition = (
      length(google_iam_deny_policy.guard) == 1 &&
      google_iam_deny_policy.guard[0].name == "clanker-test-agent-guard"
    )
    error_message = "With deny_guard the module must make the deny policy clanker-<env>-agent-guard."
  }

  assert {
    condition = alltrue([
      for permission in [
        "iam.googleapis.com/serviceAccounts.getAccessToken",
        "iam.googleapis.com/serviceAccountKeys.create",
        "cloudresourcemanager.googleapis.com/projects.setIamPolicy",
      ] : contains(google_iam_deny_policy.guard[0].rules[0].deny_rule[0].denied_permissions, permission)
    ])
    error_message = "The deny policy must deny the IAM changes and the minting of credentials."
  }

  assert {
    condition     = output.deny_guard == true
    error_message = "The output deny_guard must say that the guard is on."
  }
}

run "without_the_deny_guard_the_outputs_say_so" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    deny_guard = false
  }

  assert {
    condition     = length(google_iam_deny_policy.guard) == 0
    error_message = "Without deny_guard the module must make no deny policy."
  }

  assert {
    condition     = output.permission_guard == "" && output.deny_guard == false
    error_message = "Without deny_guard, permission_guard must be empty and deny_guard false."
  }
}

# 10-network needs compute.addresses.setLabels, which the provider calls after the insert of
# an address. A custom role holds only that permission (roles/compute.publicIpAdmin would
# allow external addresses too).
run "network_10_sets_address_labels_with_a_custom_role_of_one_permission" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  assert {
    condition     = google_project_iam_custom_role.address_labels.permissions == toset(["compute.addresses.setLabels"])
    error_message = "The custom role must hold compute.addresses.setLabels and nothing else."
  }

  assert {
    condition = contains(
      [
        for key, binding in google_project_iam_member.project : binding.role
        if startswith(key, "applier-10-network/")
      ],
      "projects/test-project/roles/clanker_test_address_labels",
    )
    error_message = "applier-10-network must hold the custom role of its environment."
  }

  assert {
    condition = !contains(
      [for binding in values(google_project_iam_member.project) : binding.role],
      "roles/compute.publicIpAdmin",
    )
    error_message = "No identity may hold roles/compute.publicIpAdmin: it allows external addresses."
  }
}

# A custom role ID has 64 characters at most and no hyphen.
run "the_custom_role_id_has_no_hyphen_and_fits_at_the_longest_env_name" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }

  variables {
    env_name = "abcdefghij-lm"
  }

  assert {
    condition = (
      google_project_iam_custom_role.address_labels.role_id == "clanker_abcdefghij_lm_address_labels" &&
      can(regex("^[a-zA-Z0-9_.]{3,64}$", google_project_iam_custom_role.address_labels.role_id))
    )
    error_message = "The custom role ID must be clanker_<env with underscores>_address_labels, with letters, digits and underscores only."
  }
}
