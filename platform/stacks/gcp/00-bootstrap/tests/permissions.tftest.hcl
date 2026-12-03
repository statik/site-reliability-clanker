# The role bindings of the agent identities, as the module agent-identities plans them. The
# google provider is a mock, so the run calls no Google API. Each mocked service account gets
# the same email; `permaudit gcp-check` ties each binding to its account through the
# configuration of the plan.
#
# scripts/verify/gcp-permissions-check.sh runs this file with `tofu test -json -verbose` and
# checks each entry of platform/stacks/gcp/permissions.yaml against the bindings of the run
# "bindings". The values here are the defaults of `permaudit gcp-check`. The grant windows
# are open, so that `clanker gcp audit setup` can make bindings from the same plan that the
# troubleshooter finds usable.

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
  project_id       = "test-project"
  state_bucket     = "test-state"
  broker_principal = ""
  grant_windows = {
    for identity in concat(["debugger"], [
      for layer in ["10-network", "20-cluster", "30-data", "40-platform", "50-app"] :
      "applier-${layer}"
    ]) :
    identity => { not_before = "2026-01-01T00:00:00Z", expires = "2030-01-01T00:00:00Z" }
  }
}

run "bindings" {
  command = plan

  module {
    source = "../../../modules/gcp/agent-identities"
  }
}
