# The role bindings of the agent identities, as the module agent-identities plans them. The
# google provider is a mock, so the run calls no Google API. Each mocked service account gets
# the same email; `permaudit gcp-check` ties each binding to its account through the
# configuration of the plan.
#
# scripts/verify/gcp-permissions-check.sh runs this file with `tofu test -json -verbose` and
# checks each entry of platform/stacks/gcp/permissions.yaml against the bindings of the run
# "bindings". The values here are the defaults of `permaudit gcp-check`; with --render, the
# script gives the project and the environment of a live check instead.

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "mock-agent@test-project.iam.gserviceaccount.com"
      member = "serviceAccount:mock-agent@test-project.iam.gserviceaccount.com"
      name   = "projects/test-project/serviceAccounts/mock-agent@test-project.iam.gserviceaccount.com"
    }
  }
}

variables {
  project_id            = "test-project"
  env_name              = "test-env"
  state_bucket          = "test-state"
  broker_principal      = "serviceAccount:clanker-test-env-core@test-project.iam.gserviceaccount.com"
  postgres_admin_secret = "clanker-test-env-postgres-admin"
  deny_guard            = true
}

run "bindings" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }
}
