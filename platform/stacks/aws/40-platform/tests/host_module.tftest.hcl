# The module of the machine of a host pack (docs/PACKS.md E.4), with the values that
# 40-platform gives it. All IDs are fakes; no run calls AWS.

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

variables {
  env_name                   = "test-env"
  region                     = "us-east-1"
  name                       = "connect-vm"
  instance_type              = "r7g.large"
  data_gb                    = 100
  vpc_id                     = "vpc-00000000"
  subnet_id                  = "subnet-0000000a"
  postgres_security_group_id = "sg-0000000d"
  postgres_port              = 5432
  database_password          = "test-password"
  permissions_boundary_arn   = "arn:aws:iam::000000000000:policy/clanker-test-env-boundary"
  workload_role_path         = "/clanker-workload/test-env/"
}

run "the_host_is_private_and_keeps_its_data" {
  command = plan

  module {
    source = "../../../modules/aws/host"
  }

  assert {
    condition = (
      aws_instance.host.metadata_options[0].http_tokens == "required" &&
      aws_instance.host.metadata_options[0].http_put_response_hop_limit == 1
    )
    error_message = "The host must require IMDSv2 with a hop limit of 1."
  }

  assert {
    condition = (
      aws_instance.host.subnet_id == "subnet-0000000a" &&
      aws_instance.host.associate_public_ip_address == false
    )
    error_message = "The host must be in the private subnet, with no public address."
  }

  assert {
    condition = (
      aws_instance.host.root_block_device[0].encrypted == true &&
      aws_instance.host.root_block_device[0].volume_type == "gp3" &&
      aws_instance.host.root_block_device[0].volume_size == 30
    )
    error_message = "The root volume must be 30 GiB of encrypted gp3."
  }

  assert {
    condition = (
      aws_ebs_volume.data.availability_zone == "us-east-1a" &&
      aws_ebs_volume.data.size == 100 && aws_ebs_volume.data.encrypted == true &&
      aws_ebs_volume.data.final_snapshot == true
    )
    error_message = "The data volume must be encrypted, in the zone of the subnet, and make a final snapshot."
  }

  assert {
    condition     = data.aws_ssm_parameter.image.name == "/aws/service/canonical/ubuntu/server/24.04/stable/current/arm64/hvm/ebs-gp3/ami-id"
    error_message = "A Graviton type must get the arm64 image of Ubuntu 24.04."
  }

  assert {
    condition = (
      aws_iam_role.host.path == "/clanker-workload/test-env/" &&
      aws_iam_role.host.name == "clanker-test-env-connect-vm-host" &&
      aws_iam_role.host.permissions_boundary == "arn:aws:iam::000000000000:policy/clanker-test-env-boundary" &&
      aws_iam_instance_profile.host.path == "/clanker-workload/test-env/"
    )
    error_message = "The instance role and profile must be workload roles of the environment, with the boundary."
  }

  assert {
    condition = (
      aws_vpc_security_group_ingress_rule.postgres.security_group_id == "sg-0000000d" &&
      aws_vpc_security_group_ingress_rule.postgres.from_port == 5432 &&
      aws_vpc_security_group_ingress_rule.postgres.to_port == 5432
    )
    error_message = "The group of PostgreSQL must admit the host on the port of PostgreSQL."
  }

  assert {
    condition = (
      aws_ssm_parameter.database_password.name == "/clanker-host/test-env/connect-vm/database-password" &&
      aws_ssm_parameter.database_password.type == "SecureString"
    )
    error_message = "The database password must be a SecureString below the path of the host."
  }

  assert {
    condition     = aws_volume_attachment.data.device_name == "/dev/sdf"
    error_message = "The data volume must be attached to the host."
  }
}

run "an_intel_type_gets_the_amd64_image" {
  command = plan

  module {
    source = "../../../modules/aws/host"
  }

  variables {
    instance_type = "r7i.large"
  }

  assert {
    condition     = endswith(data.aws_ssm_parameter.image.name, "/amd64/hvm/ebs-gp3/ami-id")
    error_message = "An x86-64 type must get the amd64 image."
  }
}

run "a_type_under_16_gib_is_refused" {
  command = plan

  module {
    source = "../../../modules/aws/host"
  }

  variables {
    instance_type = "t4g.medium"
  }

  expect_failures = [var.instance_type]
}
