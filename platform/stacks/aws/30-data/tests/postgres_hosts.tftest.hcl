# The hosts of host packs reach PostgreSQL as members of a group of 30-data, through a rule
# on the group of PostgreSQL (docs/PACKS.md E.4): the plan guard of the core refuses a layer
# above that adds a rule to a group that it did not make. All IDs are fakes.

mock_provider "aws" {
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

variables {
  name                     = "clanker-test-env"
  engine_version           = "17.10"
  storage_gb               = 20
  backup_retention_days    = 7
  admin_username           = "postgres"
  vpc_id                   = "vpc-a0000000"
  subnet_ids               = ["subnet-0000000a", "subnet-0000000b"]
  client_security_group_id = "sg-0000000a"
}

run "the_hosts_of_host_packs_have_a_group_that_postgres_admits" {
  command = plan

  module {
    source = "../../../modules/aws/postgres"
  }

  assert {
    condition = (
      aws_security_group.hosts.name == "clanker-test-env-postgres-hosts" &&
      aws_security_group.hosts.vpc_id == "vpc-a0000000" &&
      aws_vpc_security_group_ingress_rule.hosts.from_port == 5432 &&
      aws_vpc_security_group_ingress_rule.hosts.to_port == 5432 &&
      aws_vpc_security_group_ingress_rule.hosts.ip_protocol == "tcp"
    )
    error_message = "PostgreSQL must admit the members of the group of the hosts on its port."
  }
}
