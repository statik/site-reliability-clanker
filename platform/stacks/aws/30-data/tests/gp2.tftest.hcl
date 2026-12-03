# The step that removes the StorageClass gp2 of EKS (#398). A plan runs no provisioner, so
# these runs check when the step runs: once for each cluster. All IDs are fakes.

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

run "a_new_cluster_runs_the_step_again" {
  command = plan

  assert {
    condition = (
      length(terraform_data.remove_gp2.triggers_replace) == 2 &&
      terraform_data.remove_gp2.triggers_replace[0] == "clanker-test-env" &&
      terraform_data.remove_gp2.triggers_replace[1] == "dGVzdC1jYQ=="
    )
    error_message = "The step must run once for each cluster: its name and its CA."
  }
}
