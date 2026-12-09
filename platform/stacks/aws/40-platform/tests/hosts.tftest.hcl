# The machine of a host pack (docs/PACKS.md E.4). All IDs are fakes; no run calls AWS.

mock_provider "aws" {
  mock_data "aws_subnet" {
    defaults = { availability_zone = "us-east-1a" }
  }

  mock_data "aws_ssm_parameter" {
    defaults = { insecure_value = "ami-00000000000000001" }
  }

  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }

  mock_data "aws_caller_identity" {
    defaults = { account_id = "000000000000" }
  }

  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }
}

mock_provider "kubernetes" {}
mock_provider "helm" {}

override_data {
  target = data.terraform_remote_state.bootstrap
  values = {
    outputs = {
      clanker_ttl        = "168"
      permission_guard   = "arn:aws:iam::000000000000:policy/clanker-test-env-boundary"
      workload_role_path = "/clanker-workload/test-env/"
    }
  }
}

override_data {
  target = data.terraform_remote_state.network
  values = {
    outputs = {
      network_id         = "vpc-00000000"
      private_subnet_ids = ["subnet-0000000a", "subnet-0000000b"]
    }
  }
}

override_data {
  target = data.terraform_remote_state.cluster
  values = {
    outputs = {
      cluster_name                       = "clanker-test-env"
      cluster_endpoint                   = "https://cluster.example.com"
      cluster_ca_certificate             = "test-ca"
      cluster_certificate_authority_data = "dGVzdC1jYQ=="
    }
  }
}

override_data {
  target = data.terraform_remote_state.data
  values = {
    outputs = {
      postgres_host                    = "db.example.com"
      postgres_port                    = 5432
      postgres_sslmode                 = "require"
      postgres_admin_secret_ref        = "test-secret"
      postgres_hosts_security_group_id = "sg-0000000d"
      rwx_storage_class                = "efs-rwx"
      shared_fs_capacity_gb            = 5
    }
  }
}

override_data {
  target = data.aws_secretsmanager_secret_version.postgres_admin
  values = { secret_string = "{\"password\":\"test-password\"}" }
}

variables {
  env_name       = "test-env"
  state_location = "test-state"
  region         = "us-east-1"
  packs          = ["paperboat"]
}

run "no_host_without_a_host_pack" {
  command = plan

  assert {
    condition     = length(module.host) == 0 && length(output.hosts) == 0
    error_message = "An environment with no host pack must have no host."
  }
}

run "a_host_pack_gets_one_host" {
  command = plan

  variables {
    packs = ["paperboat", "connect-vm"]
    hosts = { "connect-vm" = { instance_type = "r7g.large", data_gb = 100 } }
  }

  assert {
    condition     = keys(module.host) == ["connect-vm"]
    error_message = "Each host pack must get one host module."
  }
}

run "a_host_pack_must_be_a_pack_too" {
  command = plan

  variables {
    hosts = { "connect-vm" = { instance_type = "r7g.large", data_gb = 100 } }
  }

  expect_failures = [var.hosts]
}
