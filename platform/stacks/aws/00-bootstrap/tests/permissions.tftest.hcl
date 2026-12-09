# The policies of the agent roles as AWS gets them. Unlike the other tests of this layer, this
# file uses the real AWS provider, which renders each policy document on this machine. Fake
# keys and the skip settings keep it from calling AWS, and the one data source that would
# call AWS (the caller identity) is overridden.
#
# scripts/verify/aws-permissions-check.sh runs this file with `tofu test -json -verbose`
# and checks each entry of platform/stacks/aws/permissions.yaml against the planned policies
# of the run "policies". The values here are the defaults of `permaudit check`.

provider "aws" {
  region                      = "us-east-1"
  access_key                  = "test"
  secret_key                  = "test"
  skip_credentials_validation = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
  skip_region_validation      = true
}

variables {
  env_name            = "test-env"
  broker_principal    = "arn:aws:iam::000000000000:role/test-broker"
  applier_layers      = ["10-network", "20-cluster", "30-data", "40-platform", "50-app"]
  state_bucket_arn    = "arn:aws:s3:::clanker-test-env-state-000000000000"
  evidence_bucket_arn = "arn:aws:s3:::clanker-test-env-evidence-000000000000"
  dns_zone_id         = "Z00000000000TEST"
  app_domain          = "src-test-env.example.test"
}

run "policies" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  override_data {
    target = data.aws_caller_identity.current
    values = { account_id = "000000000000" }
  }

  assert {
    condition = alltrue([
      for role in ["planner", "applier-20-cluster", "applier-30-data", "applier-40-platform"] :
      length(jsondecode(
        role == "planner"
        ? aws_iam_role_policy.planner.policy
        : aws_iam_role_policy.applier[role].policy
      ).Statement) > 0
    ])
    error_message = "The real provider must render the inline policies of the agent roles."
  }

  assert {
    condition = alltrue([
      for policy in concat(
        [aws_iam_policy.boundary, aws_iam_policy.scope_workload], values(aws_iam_policy.scope)
      ) : length(jsondecode(policy.policy).Statement) > 0
    ])
    error_message = "The real provider must render the boundary and the scope policies."
  }

  # IAM counts the characters of a managed policy without white space, at most 6,144.
  # scripts/verify/aws-emulator-check.sh checks the same on the policies that IAM keeps.
  assert {
    condition = alltrue([
      for policy in concat(
        [aws_iam_policy.boundary, aws_iam_policy.scope_workload], values(aws_iam_policy.scope)
      ) : length(jsonencode(jsondecode(policy.policy))) <= 6144
    ])
    error_message = "Each managed policy of 00-bootstrap must hold at most 6,144 characters."
  }
}
