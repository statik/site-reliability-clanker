# An upgrade must change the database in place: a replacement would create an empty
# database. A mock provider cannot show a replacement, because the real provider decides it
# when it plans. These runs therefore use the real AWS provider, which never reaches AWS:
# it has keys that do not exist, it calls no API to check them, and each endpoint is a
# closed port of this machine. The plans do not refresh, every data source that reads AWS
# and every resource except the database and its parameter group have fixed values, and the
# first run gives the database the values of an instance that exists, with the default
# parameter group of RDS.
#
# A new resource of the stack must get an override_resource here: without one, the first
# run fails to create it at the closed port.

provider "aws" {
  region                      = "us-west-2"
  access_key                  = "AKIA0000000000000000"
  secret_key                  = "not-a-key"
  skip_credentials_validation = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
  skip_region_validation      = true

  endpoints {
    acm         = "http://127.0.0.1:9"
    autoscaling = "http://127.0.0.1:9"
    bedrock     = "http://127.0.0.1:9"
    cloudwatch  = "http://127.0.0.1:9"
    ec2         = "http://127.0.0.1:9"
    ecr         = "http://127.0.0.1:9"
    ecs         = "http://127.0.0.1:9"
    elbv2       = "http://127.0.0.1:9"
    iam         = "http://127.0.0.1:9"
    kms         = "http://127.0.0.1:9"
    logs        = "http://127.0.0.1:9"
    rds         = "http://127.0.0.1:9"
    route53     = "http://127.0.0.1:9"
    ssm         = "http://127.0.0.1:9"
    sts         = "http://127.0.0.1:9"
  }
}

override_data {
  target = data.aws_caller_identity.current
  values = {
    account_id = "000000000000"
    arn        = "arn:aws:sts::000000000000:assumed-role/operator/session"
  }
}

override_data {
  target = data.aws_partition.current
  values = { partition = "aws" }
}

override_data {
  target = data.aws_iam_session_context.operator
  values = { issuer_arn = "arn:aws:iam::000000000000:role/operator" }
}

override_data {
  target = data.aws_vpc.this
  values = {
    cidr_block = "10.20.0.0/16"
    cidr_block_associations = [
      { association_id = "vpc-cidr-assoc-1", cidr_block = "10.20.0.0/16", state = "associated" },
    ]
  }
}

override_data {
  target = data.aws_route53_zone.this
  values = { name = "example.com" }
}

override_data {
  target = data.aws_iam_policy_document.settings_key
  values = { json = "{}" }
}

override_data {
  target = data.aws_iam_policy_document.runner_execution
  values = { json = "{}" }
}

override_data {
  target = data.aws_iam_policy_document.keycloak_execution
  values = { json = "{}" }
}

override_data {
  target = data.aws_iam_policy_document.ecs_tasks_trust
  values = { json = "{}" }
}

override_data {
  target = data.aws_iam_policy_document.ec2_trust
  values = { json = "{}" }
}

override_data {
  target = data.aws_iam_policy_document.core
  values = { json = "{}" }
}

override_resource { target = aws_acm_certificate_validation.this }
override_resource { target = aws_autoscaling_group.core }
override_resource {
  target = aws_cloudwatch_log_group.keycloak
  values = { arn = "arn:aws:logs:us-west-2:000000000000:log-group:keycloak" }
}

override_resource {
  target = aws_cloudwatch_log_group.runner
  values = { arn = "arn:aws:logs:us-west-2:000000000000:log-group:runner" }
}

override_resource { target = aws_cloudwatch_metric_alarm.database }
override_resource { target = aws_db_subnet_group.core }
override_resource { target = aws_ecr_lifecycle_policy.application }
override_resource { target = aws_ecr_lifecycle_policy.runner }
override_resource { target = aws_ecr_repository.application }
override_resource { target = aws_ecr_repository.runner }
override_resource {
  target = aws_ecs_cluster.this
  values = { arn = "arn:aws:ecs:us-west-2:000000000000:cluster/clanker-test" }
}

override_resource { target = aws_ecs_service.keycloak }
override_resource {
  target = aws_ecs_task_definition.keycloak
  values = { arn = "arn:aws:ecs:us-west-2:000000000000:task-definition/clanker-test-keycloak:1" }
}

override_resource {
  target = aws_ecs_task_definition.runner
  values = { arn = "arn:aws:ecs:us-west-2:000000000000:task-definition/clanker-test-runner:1" }
}

override_resource {
  target = aws_iam_instance_profile.core
  values = { arn = "arn:aws:iam::000000000000:instance-profile/clanker-test-core" }
}

override_resource { target = aws_iam_role_policy.core }
override_resource { target = aws_iam_role_policy.keycloak_execution }
override_resource { target = aws_iam_role_policy.runner_execution }
override_resource {
  target = aws_iam_role.core
  values = { arn = "arn:aws:iam::000000000000:role/clanker-test-core" }
}

override_resource {
  target = aws_iam_role.keycloak_execution
  values = { arn = "arn:aws:iam::000000000000:role/clanker-test-keycloak-execution" }
}

override_resource {
  target = aws_iam_role.runner_execution
  values = { arn = "arn:aws:iam::000000000000:role/clanker-test-runner-execution" }
}

override_resource { target = aws_kms_alias.settings }
override_resource {
  target = aws_kms_key.settings
  values = { arn = "arn:aws:kms:us-west-2:000000000000:key/test" }
}

override_resource { target = aws_launch_template.core }
override_resource { target = aws_lb_listener_rule.core }
override_resource { target = aws_lb_listener_rule.keycloak }
override_resource { target = aws_lb_listener_rule.keycloak_root }
override_resource {
  target = aws_lb_listener.http
  values = { arn = "arn:aws:elasticloadbalancing:us-west-2:000000000000:listener/app/test/1/1" }
}

override_resource {
  target = aws_lb_listener.https
  values = { arn = "arn:aws:elasticloadbalancing:us-west-2:000000000000:listener/app/test/1/2" }
}

override_resource {
  target = aws_lb_target_group.core
  values = { arn = "arn:aws:elasticloadbalancing:us-west-2:000000000000:targetgroup/core/3" }
}

override_resource {
  target = aws_lb_target_group.keycloak
  values = { arn = "arn:aws:elasticloadbalancing:us-west-2:000000000000:targetgroup/keycloak/4" }
}

override_resource {
  target = aws_lb.this
  values = { arn = "arn:aws:elasticloadbalancing:us-west-2:000000000000:loadbalancer/app/test/1" }
}

override_resource { target = aws_route53_record.alias }
override_resource { target = aws_route53_record.validation }
override_resource { target = aws_security_group.core }
override_resource { target = aws_security_group.keycloak }
override_resource { target = aws_security_group.load_balancer }
override_resource { target = aws_security_group.runner }
override_resource { target = aws_ssm_parameter.bootstrap }
override_resource { target = aws_ssm_parameter.core }
override_resource { target = aws_ssm_parameter.idp }
override_resource { target = aws_ssm_parameter.written }
override_resource { target = aws_vpc_security_group_egress_rule.all }
override_resource { target = aws_vpc_security_group_egress_rule.load_balancer_to_core }
override_resource { target = aws_vpc_security_group_egress_rule.load_balancer_to_keycloak }
override_resource { target = aws_vpc_security_group_ingress_rule.core_from_load_balancer }
override_resource { target = aws_vpc_security_group_ingress_rule.core_from_runner }
override_resource { target = aws_vpc_security_group_ingress_rule.database_from_core }
override_resource { target = aws_vpc_security_group_ingress_rule.keycloak_from_load_balancer }
override_resource { target = aws_vpc_security_group_ingress_rule.load_balancer_from_cidr }
override_resource { target = aws_vpc_security_group_ingress_rule.load_balancer_from_router }

override_resource {
  target = aws_acm_certificate.this
  values = {
    arn = "arn:aws:acm:us-west-2:000000000000:certificate/test"
    domain_validation_options = [
      {
        domain_name           = "src-test.example.com"
        resource_record_name  = "_a.src-test.example.com."
        resource_record_type  = "CNAME"
        resource_record_value = "_a.acm-validations.aws."
      },
      {
        domain_name           = "src-test-idp.example.com"
        resource_record_name  = "_b.src-test-idp.example.com."
        resource_record_type  = "CNAME"
        resource_record_value = "_b.acm-validations.aws."
      },
    ]
  }
}

override_resource {
  target = aws_security_group.database
  values = { id = "sg-0000000000000000d" }
}

variables {
  env_name           = "test"
  region             = "us-west-2"
  vpc_id             = "vpc-fa11fa11fa11fa11f"
  private_subnet_ids = ["subnet-00000000000000000", "subnet-00000000000000001"]
  zone_id            = "ZZONETEST"
  required_tags      = { "example:team" = "platform" }
  keycloak_realm     = file("../keycloak-realm.json")
}

# The database as it runs: created by an earlier apply, with the class of a test
# environment and the default parameter group of RDS.
run "the_database_runs" {
  command = apply

  override_resource {
    target = aws_db_parameter_group.core
    values = {
      id   = "default.postgres18"
      name = "default.postgres18"
      arn  = "arn:aws:rds:us-west-2:000000000000:pg:default.postgres18"
    }
  }

  override_resource {
    target = aws_db_instance.core
    values = {
      id                    = "db-EXISTINGINSTANCE0000000000"
      resource_id           = "db-EXISTINGINSTANCE0000000000"
      arn                   = "arn:aws:rds:us-west-2:000000000000:db:clanker-test-core"
      address               = "clanker-test-core.abcdefghijkl.us-west-2.rds.amazonaws.com"
      engine_version_actual = "18.3"
    }
  }
}

run "the_own_parameter_group_changes_the_database_in_place" {
  command = plan

  plan_options {
    refresh = false
  }

  override_resource {
    target = aws_db_parameter_group.core
    values = {
      id   = "clanker-test-core-pg18-20261202000000000000000001"
      name = "clanker-test-core-pg18-20261202000000000000000001"
      arn  = "arn:aws:rds:us-west-2:000000000000:pg:clanker-test-core-pg18-20261202000000000000000001"
    }
  }

  assert {
    condition = (
      aws_db_instance.core.resource_id == "db-EXISTINGINSTANCE0000000000" &&
      aws_db_instance.core.parameter_group_name == "clanker-test-core-pg18-20261202000000000000000001"
    )
    error_message = "The own parameter group must change the database in place."
  }
}

run "a_production_class_changes_the_database_in_place" {
  command = plan

  plan_options {
    refresh = false
  }

  variables {
    database_instance_class = "db.t4g.small"
  }

  override_resource {
    target = aws_db_parameter_group.core
    values = {
      id   = "clanker-test-core-pg18-20261202000000000000000001"
      name = "clanker-test-core-pg18-20261202000000000000000001"
      arn  = "arn:aws:rds:us-west-2:000000000000:pg:clanker-test-core-pg18-20261202000000000000000001"
    }
  }

  # A replacement makes the ID unknown in the plan, and the condition then fails.
  assert {
    condition = (
      aws_db_instance.core.resource_id == "db-EXISTINGINSTANCE0000000000" &&
      aws_db_instance.core.instance_class == "db.t4g.small"
    )
    error_message = "A new class must change the database in place."
  }
}

run "longer_backups_change_the_database_in_place" {
  command = plan

  plan_options {
    refresh = false
  }

  variables {
    database_backup_days = 35
  }

  override_resource {
    target = aws_db_parameter_group.core
    values = {
      id   = "clanker-test-core-pg18-20261202000000000000000001"
      name = "clanker-test-core-pg18-20261202000000000000000001"
      arn  = "arn:aws:rds:us-west-2:000000000000:pg:clanker-test-core-pg18-20261202000000000000000001"
    }
  }

  assert {
    condition = (
      aws_db_instance.core.resource_id == "db-EXISTINGINSTANCE0000000000" &&
      aws_db_instance.core.backup_retention_period == 35
    )
    error_message = "Longer backups must change the database in place."
  }
}

run "a_standby_in_a_second_zone_changes_the_database_in_place" {
  command = plan

  plan_options {
    refresh = false
  }

  variables {
    database_instance_class = "db.t4g.small"
    database_multi_az       = true
  }

  override_resource {
    target = aws_db_parameter_group.core
    values = {
      id   = "clanker-test-core-pg18-20261202000000000000000001"
      name = "clanker-test-core-pg18-20261202000000000000000001"
      arn  = "arn:aws:rds:us-west-2:000000000000:pg:clanker-test-core-pg18-20261202000000000000000001"
    }
  }

  assert {
    condition = (
      aws_db_instance.core.resource_id == "db-EXISTINGINSTANCE0000000000" &&
      aws_db_instance.core.multi_az
    )
    error_message = "A standby in a second zone must change the database in place."
  }
}
