# The default tags of the provider of 30-data. The provider block names local.default_tags.
# A mocked provider does not read the provider block, so these runs check the local, and a
# Go test of cmd/clanker checks that the provider block of each layer names it. All IDs,
# tag keys and tag values are fakes.

mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "000000000000" }
  }

  mock_resource "aws_db_instance" {
    defaults = {
      master_user_secret = [{
        kms_key_id    = "arn:aws:kms:us-east-1:000000000000:key/test-key"
        secret_arn    = "arn:aws:secretsmanager:us-east-1:000000000000:secret:rds!db-test"
        secret_status = "active"
      }]
    }
  }
}

mock_provider "kubernetes" {}

override_data {
  target = data.terraform_remote_state.bootstrap
  values = { outputs = { clanker_ttl = "168" } }
}

override_data {
  target = data.terraform_remote_state.network
  values = {
    outputs = {
      network_id         = "vpc-a0000000"
      private_subnet_ids = ["subnet-0000000a", "subnet-0000000b"]
    }
  }
}

override_data {
  target = data.terraform_remote_state.cluster
  values = {
    outputs = {
      cluster_name           = "clanker-test-env"
      cluster_endpoint       = "https://cluster.example.com"
      cluster_ca_certificate = "test-ca"
      node_security_group_id = "sg-0000000a"

      cluster_certificate_authority_data = "dGVzdC1jYQ=="
    }
  }
}

variables {
  env_name              = "test-env"
  state_location        = "test-state"
  region                = "us-east-1"
  postgres_version      = "17.10"
  postgres_storage_gb   = 20
  shared_fs_capacity_gb = 5
  backup_retention_days = 7
}

run "default_tags_carry_the_required_tags" {
  command = plan

  variables {
    required_tags = { team = "test-team-value", cost-center = "test-cost-value" }
  }

  assert {
    condition = local.default_tags == {
      team          = "test-team-value"
      cost-center   = "test-cost-value"
      clanker_env   = "test-env"
      clanker_layer = "30-data"
      clanker_ttl   = "168"
    }
    error_message = "The default tags must be the required tags and the clanker_* tags."
  }
}

run "a_clanker_tag_wins_over_a_required_tag" {
  command = plan

  variables {
    required_tags = { clanker_env = "must-not-win", clanker_ttl = "0", team = "test-team-value" }
  }

  assert {
    condition = local.default_tags == {
      team          = "test-team-value"
      clanker_env   = "test-env"
      clanker_layer = "30-data"
      clanker_ttl   = "168"
    }
    error_message = "A clanker_* tag must win over a required tag with the same key."
  }
}

run "without_required_tags_the_default_tags_are_the_clanker_tags" {
  command = plan

  assert {
    condition = local.default_tags == {
      clanker_env = "test-env", clanker_layer = "30-data", clanker_ttl = "168"
    }
    error_message = "Without required tags the default tags must be the three clanker_* tags."
  }
}
