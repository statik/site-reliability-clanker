# The home stack with mock providers: no AWS account is used. A mock provider cannot render
# a policy document, so the runs check the statements that a document renders into JSON.

mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = {
      account_id = "123456789012"
      arn        = "arn:aws:sts::123456789012:assumed-role/operator/session"
    }
  }

  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }

  mock_data "aws_iam_session_context" {
    defaults = { issuer_arn = "arn:aws:iam::123456789012:role/admin/operator" }
  }

  mock_data "aws_vpc" {
    defaults = {
      cidr_block = "10.20.0.0/16"
      cidr_block_associations = [
        { association_id = "vpc-cidr-assoc-1", cidr_block = "10.20.0.0/16", state = "associated" },
        { association_id = "vpc-cidr-assoc-2", cidr_block = "100.64.0.0/16", state = "associated" },
        { association_id = "vpc-cidr-assoc-3", cidr_block = "10.99.0.0/16", state = "disassociated" },
      ]
    }
  }

  mock_data "aws_route53_zone" {
    defaults = { name = "example.com" }
  }

  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }

  mock_resource "aws_acm_certificate" {
    defaults = {
      arn = "arn:aws:acm:us-west-2:123456789012:certificate/test"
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

  mock_resource "aws_db_instance" {
    defaults = { address = "clanker-test.abcdefghijkl.us-west-2.rds.amazonaws.com" }
  }

  mock_resource "aws_db_parameter_group" {
    defaults = { name = "clanker-test-core-pg18-20261202000000000000000001" }
  }

  mock_resource "aws_lb" {
    defaults = {
      arn      = "arn:aws:elasticloadbalancing:us-west-2:123456789012:loadbalancer/app/test/1"
      dns_name = "internal-clanker-test-1.us-west-2.elb.amazonaws.com"
      zone_id  = "ZLBTEST"
    }
  }

  mock_resource "aws_lb_listener" {
    defaults = {
      arn = "arn:aws:elasticloadbalancing:us-west-2:123456789012:listener/app/test/1/2"
    }
  }

  mock_resource "aws_lb_target_group" {
    defaults = {
      arn = "arn:aws:elasticloadbalancing:us-west-2:123456789012:targetgroup/test/3"
    }
  }

  mock_resource "aws_iam_instance_profile" {
    defaults = { arn = "arn:aws:iam::123456789012:instance-profile/clanker-test-core" }
  }

  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::123456789012:role/test" }
  }

  mock_resource "aws_ssm_parameter" {
    defaults = { arn = "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/x" }
  }

  mock_resource "aws_cloudwatch_log_group" {
    defaults = { arn = "arn:aws:logs:us-west-2:123456789012:log-group:test" }
  }

  mock_resource "aws_ecs_cluster" {
    defaults = { arn = "arn:aws:ecs:us-west-2:123456789012:cluster/clanker-test" }
  }

  mock_resource "aws_ecs_task_definition" {
    defaults = {
      arn = "arn:aws:ecs:us-west-2:123456789012:task-definition/clanker-test-runner:1"
    }
  }

  mock_resource "aws_ecr_repository" {
    defaults = {
      arn            = "arn:aws:ecr:us-west-2:123456789012:repository/clanker-test-runner"
      repository_url = "123456789012.dkr.ecr.us-west-2.amazonaws.com/clanker-test-runner"
    }
  }

  mock_resource "aws_launch_template" {
    defaults = { id = "lt-0123456789abcdef0" }
  }

  mock_resource "aws_kms_key" {
    defaults = { arn = "arn:aws:kms:us-west-2:123456789012:key/test" }
  }
}

mock_provider "random" {}

mock_provider "tls" {}

# The Ed25519 key of test 1 in RFC 8032, so that the signing key has a known value.
override_resource {
  target = tls_private_key.signing
  values = {
    private_key_pem_pkcs8 = <<-EOT
      -----BEGIN PRIVATE KEY-----
      MC4CAQAwBQYDK2VwBCIEIJ1hsZ3v/VpguoRK9JLsLMREScVpezJpGXA7rAMcrn9g
      -----END PRIVATE KEY-----
    EOT
    public_key_pem        = <<-EOT
      -----BEGIN PUBLIC KEY-----
      MCowBQYDK2VwAyEA11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo=
      -----END PUBLIC KEY-----
    EOT
  }
}

override_resource {
  target = aws_iam_role.core
  values = { arn = "arn:aws:iam::123456789012:role/clanker-test-core" }
}

override_resource {
  target = aws_iam_role.runner_execution
  values = { arn = "arn:aws:iam::123456789012:role/clanker-test-runner-execution" }
}

override_resource {
  target = aws_iam_role.keycloak_execution
  values = { arn = "arn:aws:iam::123456789012:role/clanker-test-keycloak-execution" }
}

override_resource {
  target = aws_ecr_repository.application
  values = {
    repository_url = "123456789012.dkr.ecr.us-west-2.amazonaws.com/clanker-test/paperboat"
  }
}

override_resource {
  target = aws_security_group.runner
  values = { id = "sg-0123456789abcdef0" }
}

variables {
  env_name                 = "test"
  region                   = "us-west-2"
  vpc_id                   = "vpc-0123456789abcdef0"
  private_subnet_ids       = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
  router_security_group_id = "sg-0fedcba9876543210"
  zone_id                  = "ZZONETEST"
  required_tags            = { "example:team" = "platform", "example:owner" = "owner@example.com" }
  keycloak_realm           = file("../keycloak-realm.json")
}

run "phase_one_creates_no_instance_and_no_runner_task" {
  command = apply

  assert {
    condition     = length(aws_launch_template.core) == 0 && length(aws_autoscaling_group.core) == 0
    error_message = "Phase 1 must not create the instance of the core."
  }

  assert {
    condition = (
      length(aws_ecs_task_definition.runner) == 0 &&
      !contains(keys(aws_ssm_parameter.core), "CLANKER_AWS_RUNNER")
    )
    error_message = "Phase 1 must not create the runner task definition or CLANKER_AWS_RUNNER."
  }

  assert {
    condition     = aws_ssm_parameter.bootstrap.name == "/src/test/CLANKER_AWS_BOOTSTRAP"
    error_message = "Phase 1 must create the slot of CLANKER_AWS_BOOTSTRAP."
  }

  assert {
    condition = (
      output.runner_task_definition_arn == null && output.core_autoscaling_group == null
    )
    error_message = "The outputs of phase 2 must be null in phase 1."
  }
}

run "load_balancer_is_internal_with_tls" {
  command = apply

  assert {
    condition     = aws_lb.this.internal && aws_lb.this.load_balancer_type == "application"
    error_message = "The load balancer must be an internal ALB."
  }

  assert {
    condition     = toset(aws_lb.this.subnets) == toset(var.private_subnet_ids)
    error_message = "The load balancer must be in the private subnets."
  }

  assert {
    condition = (
      aws_lb_listener.https.protocol == "HTTPS" && aws_lb_listener.https.port == 443 &&
      aws_lb_listener.https.certificate_arn == aws_acm_certificate_validation.this.certificate_arn
    )
    error_message = "The listener must serve HTTPS on 443 with the validated certificate."
  }

  assert {
    condition = (
      aws_lb_listener.http.port == 80 &&
      aws_lb_listener.http.default_action[0].type == "redirect" &&
      aws_lb_listener.http.default_action[0].redirect[0].protocol == "HTTPS"
    )
    error_message = "Port 80 must redirect to HTTPS."
  }

  assert {
    condition = (
      [for c in aws_lb_listener_rule.core.condition : c.host_header[0].values] ==
      [toset(["src-test.example.com"])] &&
      aws_lb_listener_rule.core.action[0].target_group_arn == aws_lb_target_group.core.arn &&
      aws_lb_target_group.core.port == 7070 &&
      [for c in aws_lb_listener_rule.keycloak.condition : c.host_header[0].values] ==
      [toset(["src-test-idp.example.com"])] &&
      aws_lb_listener_rule.keycloak.action[0].target_group_arn == aws_lb_target_group.keycloak.arn
    )
    error_message = "Each name must go to its own target group, the core on port 7070."
  }

  assert {
    condition = (
      aws_lb_listener_rule.keycloak_root.priority < aws_lb_listener_rule.keycloak.priority &&
      [
        for c in aws_lb_listener_rule.keycloak_root.condition :
        c.host_header[0].values if length(c.host_header) > 0
      ] == [toset(["src-test-idp.example.com"])] &&
      [
        for c in aws_lb_listener_rule.keycloak_root.condition :
        c.path_pattern[0].values if length(c.path_pattern) > 0
      ] == [toset(["/"])] &&
      aws_lb_listener_rule.keycloak_root.action[0].type == "redirect" &&
      aws_lb_listener_rule.keycloak_root.action[0].redirect[0].host == "src-test.example.com" &&
      aws_lb_listener_rule.keycloak_root.action[0].redirect[0].path == "/" &&
      aws_lb_listener_rule.keycloak_root.action[0].redirect[0].protocol == "HTTPS" &&
      aws_lb_listener_rule.keycloak_root.action[0].redirect[0].status_code == "HTTP_302"
    )
    error_message = "Only the root of the Keycloak name must redirect to the dashboard."
  }

  assert {
    condition = (
      aws_lb_target_group.core.health_check[0].path == "/livez" &&
      aws_lb_target_group.core.health_check[0].matcher == "200"
    )
    error_message = "The load balancer must check the liveness of the core, /livez, not /healthz."
  }

  assert {
    condition = (
      aws_acm_certificate.this.domain_name == "src-test.example.com" &&
      aws_acm_certificate.this.subject_alternative_names == toset(["src-test-idp.example.com"]) &&
      toset(keys(aws_route53_record.validation)) ==
      toset(["src-test.example.com", "src-test-idp.example.com"])
    )
    error_message = "The certificate must cover both names, with a validation record for each."
  }

  assert {
    condition = alltrue([
      for record in aws_route53_record.alias :
      record.alias[0].name == aws_lb.this.dns_name && record.type == "A"
    ])
    error_message = "Both names must be aliases of the load balancer."
  }

  assert {
    condition = (
      toset([
        for rule in aws_vpc_security_group_ingress_rule.load_balancer_from_router :
        rule.referenced_security_group_id
      ]) == toset([var.router_security_group_id]) &&
      toset([
        for rule in aws_vpc_security_group_ingress_rule.load_balancer_from_router : rule.from_port
      ]) == toset([80, 443])
    )
    error_message = "With a router group, the load balancer must admit 443 and 80 from it."
  }

  assert {
    condition = (
      toset([
        for rule in aws_vpc_security_group_ingress_rule.load_balancer_from_cidr :
        "${rule.cidr_ipv4} ${rule.from_port}-${rule.to_port}"
      ]) ==
      toset([
        "10.20.0.0/16 443-443", "10.20.0.0/16 80-80", "100.64.0.0/16 443-443", "100.64.0.0/16 80-80",
      ])
    )
    error_message = "The load balancer must admit 443 and 80 from each associated range of the VPC, and from no other range."
  }
}

run "load_balancer_without_a_router_admits_the_vpc_and_the_access_ranges" {
  command = apply

  variables {
    router_security_group_id = null
    access_cidrs             = ["10.8.0.0/16", "192.168.40.0/24", "10.20.0.0/16", "10.8.0.0/16"]
  }

  assert {
    condition     = length(aws_vpc_security_group_ingress_rule.load_balancer_from_router) == 0
    error_message = "Without a router group, the load balancer must have no rule for a router."
  }

  assert {
    condition = (
      toset([
        for rule in aws_vpc_security_group_ingress_rule.load_balancer_from_cidr :
        "${rule.cidr_ipv4} ${rule.from_port}"
      ]) ==
      toset([
        "10.20.0.0/16 443", "10.20.0.0/16 80", "100.64.0.0/16 443", "100.64.0.0/16 80",
        "10.8.0.0/16 443", "10.8.0.0/16 80", "192.168.40.0/24 443", "192.168.40.0/24 80",
      ]) &&
      length(aws_vpc_security_group_ingress_rule.load_balancer_from_cidr) == 8
    )
    error_message = "The load balancer must admit the ranges of the VPC and each access range once."
  }

  assert {
    condition = alltrue([
      for rule in aws_vpc_security_group_ingress_rule.load_balancer_from_cidr :
      rule.description == (contains(["10.8.0.0/16", "192.168.40.0/24"], rule.cidr_ipv4)
        ? "${upper(rule.from_port == 443 ? "https" : "http")} from an access range"
      : "${upper(rule.from_port == 443 ? "https" : "http")} from the VPC")
    ])
    error_message = "Each rule must say whether it admits the VPC or an access range."
  }

  # 20-cluster leaves out the ranges of the VPC, which it admits already.
  assert {
    condition = (
      jsondecode(nonsensitive(
        aws_ssm_parameter.core["CLANKER_AWS_LAYER_VARIABLES"].value
      )).cluster_api_cidrs == var.access_cidrs &&
      jsondecode(nonsensitive(
        aws_ssm_parameter.core["CLANKER_AWS_LAYER_VARIABLES"].value
        )).cluster_api_security_group_ids == [aws_security_group.core.id,
      aws_security_group.runner.id]
    )
    error_message = "The API server must admit the access ranges, and no router without one."
  }
}

run "an_access_range_must_be_an_ipv4_range" {
  command = plan

  variables {
    access_cidrs = ["10.8.0.1/16"]
  }

  expect_failures = [var.access_cidrs]
}

run "a_router_group_must_be_a_security_group" {
  command = plan

  variables {
    router_security_group_id = "router"
  }

  expect_failures = [var.router_security_group_id]
}

run "no_value_holds_an_instance_address" {
  command = apply

  assert {
    condition = (
      output.core_url == "https://src-test.example.com" &&
      output.collector_endpoint == "https://src-test.example.com/otlp" &&
      output.oidc_issuer == "https://src-test-idp.example.com/realms/clanker" &&
      aws_ssm_parameter.core["CLANKER_PUBLIC_URL"].value == "https://src-test.example.com" &&
      aws_ssm_parameter.core["CLANKER_OIDC_ISSUER"].value == output.oidc_issuer
    )
    error_message = "The URLs must use the names on the load balancer."
  }

  assert {
    condition = alltrue([
      for value in concat(
        [output.core_url, output.collector_endpoint, output.idp_url, output.oidc_issuer],
        [for parameter in aws_ssm_parameter.core : nonsensitive(parameter.value)],
        [
          for variable in jsondecode(
            aws_ecs_task_definition.keycloak.container_definitions
          )[0].environment : variable.value
        ],
      ) : length(regexall("(^|[^0-9.])[0-9]{1,3}(\\.[0-9]{1,3}){3}([^0-9.]|$)", value)) == 0
    ])
    error_message = "No output, parameter or variable of Keycloak may hold an IP address."
  }

  assert {
    condition = aws_ssm_parameter.core["CLANKER_DATABASE_URL"].value == join("", [
      "postgres://clanker:", random_password.database.result,
      "@clanker-test.abcdefghijkl.us-west-2.rds.amazonaws.com:5432/clanker?sslmode=require",
      "&options=-c%20statement_timeout%3D5min",
    ])
    error_message = "The database URL must name the RDS host, require TLS and limit each statement."
  }
}

run "settings_are_secure_parameters_below_one_path" {
  command = apply

  assert {
    condition = alltrue([
      for parameter in concat(
        values(aws_ssm_parameter.core), values(aws_ssm_parameter.idp),
        values(aws_ssm_parameter.written), [aws_ssm_parameter.bootstrap],
      ) :
      parameter.type == "SecureString" && parameter.key_id == aws_kms_key.settings.arn &&
      startswith(parameter.name, "/src/test/")
    ])
    error_message = "Each setting must be a SecureString with the key of the stack below /src/test."
  }

  assert {
    condition = toset(keys(aws_ssm_parameter.core)) == toset([
      "CLANKER_DATABASE_URL", "CLANKER_SIGNING_KEY", "CLANKER_PUBLIC_URL", "CLANKER_OIDC_ISSUER",
      "CLANKER_OIDC_CLIENT_ID", "CLANKER_OIDC_CLIENT_SECRET", "CLANKER_ADMIN_EMAIL",
      "CLANKER_APPROVER_EMAILS", "CLANKER_AWS_LAYER_VARIABLES",
    ])
    error_message = "Phase 1 must write the database, the key, the sign-in and the layer inputs."
  }

  assert {
    condition = alltrue([
      for parameter in aws_ssm_parameter.idp : startswith(parameter.name, "/src/test/idp/")
    ])
    error_message = "The settings of Keycloak must be one level below the path of the core."
  }

  assert {
    condition = (
      aws_ssm_parameter.core["CLANKER_SIGNING_KEY"].value ==
      "nWGxne/9WmC6hEr0kuwsxERJxWl7MmkZcDusAxyuf2DXWpgBgrEKt9VL/tPJZAc6DuFy89qmIyWvAhpo9wdRGg=="
    )
    error_message = "The signing key must be the seed and then the public key, in base64."
  }

  assert {
    condition = (
      aws_ssm_parameter.core["CLANKER_ADMIN_EMAIL"].value == "admin@src-test-idp.example.com" &&
      aws_ssm_parameter.core["CLANKER_APPROVER_EMAILS"].value ==
      "approver@src-test-idp.example.com" &&
      aws_ssm_parameter.core["CLANKER_OIDC_CLIENT_ID"].value == "clanker" &&
      aws_ssm_parameter.core["CLANKER_OIDC_CLIENT_SECRET"].value ==
      aws_ssm_parameter.idp["CLANKER_OIDC_CLIENT_SECRET"].value
    )
    error_message = "The core and Keycloak must share the client, its secret and the two approvers."
  }

  assert {
    condition     = output.parameter_path == "/src/test"
    error_message = "The outputs must name the parameter path."
  }
}

run "the_layers_get_the_inputs_of_the_account" {
  command = apply

  assert {
    condition = jsondecode(nonsensitive(
      aws_ssm_parameter.core["CLANKER_AWS_LAYER_VARIABLES"].value
      )) == {
      existing_network_id         = "vpc-0123456789abcdef0"
      existing_private_subnet_ids = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
      image_registry              = "123456789012.dkr.ecr.us-west-2.amazonaws.com/clanker-test"
      required_tags = {
        "example:team" = "platform", "example:owner" = "owner@example.com"
      }
      operator_principal_arn = "arn:aws:iam::123456789012:role/admin/operator"
      dns_zone_id            = "ZZONETEST"
      app_domain             = "src-test.example.com"
      cluster_api_cidrs      = []
      cluster_api_security_group_ids = [
        aws_security_group.core.id, aws_security_group.runner.id, var.router_security_group_id,
      ]
    }
    error_message = "The layer inputs must be the network, the registry, the tags, the operator, the zone and the domain of the record of the packs, and the paths to the API server."
  }

  assert {
    condition = (
      output.image_registry == "123456789012.dkr.ecr.us-west-2.amazonaws.com/clanker-test" &&
      aws_ecr_repository.application.name == "clanker-test/paperboat" &&
      aws_ecr_repository.application.force_delete
    )
    error_message = "Paperboat images go to <image_registry>/paperboat, which a destroy removes."
  }

  assert {
    condition     = !contains(keys(aws_ssm_parameter.core), "OPENROUTER_API_KEY")
    error_message = "Without a model key there must be no parameter OPENROUTER_API_KEY."
  }

  assert {
    condition = !anytrue([
      for name in keys(aws_ssm_parameter.core) : startswith(name, "CLANKER_PACK_")
    ])
    error_message = "Without a licence key there must be no parameter of a pack."
  }
}

run "a_model_key_becomes_a_setting_of_the_core" {
  command = apply

  variables {
    model_api_key = "sk-or-v1-test-key-of-the-stack"
  }

  assert {
    condition = (
      nonsensitive(aws_ssm_parameter.core["OPENROUTER_API_KEY"].value) ==
      "sk-or-v1-test-key-of-the-stack" &&
      aws_ssm_parameter.core["OPENROUTER_API_KEY"].name == "/src/test/OPENROUTER_API_KEY"
    )
    error_message = "The model key must be the parameter OPENROUTER_API_KEY below /src/test."
  }
}

run "the_connect_licence_key_becomes_a_setting_of_both_packs" {
  command = apply

  variables {
    connect_license_key = "TEST-KEY-0042-ABCD"
  }

  assert {
    condition = alltrue([
      for name in ["CLANKER_PACK_CONNECT_LICENSE_KEY", "CLANKER_PACK_CONNECT_VM_LICENSE_KEY"] :
      nonsensitive(aws_ssm_parameter.core[name].value) == "TEST-KEY-0042-ABCD" &&
      aws_ssm_parameter.core[name].name == "/src/test/${name}" &&
      aws_ssm_parameter.core[name].type == "SecureString"
    ])
    error_message = "The licence key must be a SecureString for connect and for connect-vm."
  }
}

run "the_number_of_t3_approvers_becomes_a_setting_of_the_core" {
  command = apply

  variables {
    t3_approvers = 1
  }

  assert {
    condition = (
      aws_ssm_parameter.core["CLANKER_T3_APPROVERS"].value == "1" &&
      aws_ssm_parameter.core["CLANKER_T3_APPROVERS"].name == "/src/test/CLANKER_T3_APPROVERS"
    )
    error_message = "t3_approvers must be the parameter CLANKER_T3_APPROVERS below /src/test."
  }

  assert {
    condition = (
      aws_ssm_parameter.core["CLANKER_APPROVER_EMAILS"].value ==
      "approver@src-test-idp.example.com" &&
      contains(keys(local.realm_values), "REALM_APPROVER_EMAIL")
    )
    error_message = "With one approver the second user of Keycloak must stay an approver."
  }
}

run "a_third_t3_approver_fails_the_plan" {
  command = plan

  variables {
    t3_approvers = 3
  }

  expect_failures = [var.t3_approvers]
}

# A mock gives every profile the same routing: here that of a us. profile from us-west-2.
run "bedrock_models_become_settings_and_a_statement_of_the_core" {
  command = apply

  variables {
    bedrock_models = {
      triage       = "us.anthropic.claude-haiku-5-5"
      explainer    = "us.anthropic.claude-haiku-5-5"
      author       = "us.anthropic.claude-sonnet-5-5"
      investigator = "us.anthropic.claude-sonnet-5-5"
      reviewer     = "us.anthropic.claude-sonnet-5-5"
    }
  }

  override_data {
    target = data.aws_bedrock_inference_profile.model
    values = {
      models = [
        { model_arn = "arn:aws:bedrock:us-east-1::foundation-model/anthropic.claude-test" },
        { model_arn = "arn:aws:bedrock:us-east-2::foundation-model/anthropic.claude-test" },
        { model_arn = "arn:aws:bedrock:us-west-2::foundation-model/anthropic.claude-test" },
      ]
    }
  }

  assert {
    condition = [
      for statement in data.aws_iam_policy_document.core.statement : {
        actions   = toset(statement.actions)
        resources = toset(statement.resources)
      } if statement.sid == "InvokeTheModels"
      ] == [{
        actions = toset(["bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream"])
        resources = toset([
          "arn:aws:bedrock:us-west-2:123456789012:inference-profile/us.anthropic.claude-haiku-5-5",
          "arn:aws:bedrock:us-west-2:123456789012:inference-profile/us.anthropic.claude-sonnet-5-5",
          "arn:aws:bedrock:us-east-1::foundation-model/anthropic.claude-test",
          "arn:aws:bedrock:us-east-2::foundation-model/anthropic.claude-test",
          "arn:aws:bedrock:us-west-2::foundation-model/anthropic.claude-test",
        ])
    }]
    error_message = "The core may invoke the chosen profiles and the models in each region they route to."
  }

  assert {
    condition     = length(data.aws_iam_policy_document.core.statement) == 15
    error_message = "With Bedrock the role of the core has its fourteen statements and the one for the models."
  }

  assert {
    condition = {
      for name in [
        "CLANKER_LLM_PROVIDER", "CLANKER_LLM_MODEL_TRIAGE", "CLANKER_LLM_MODEL_EXPLAINER",
        "CLANKER_LLM_MODEL_AUTHOR", "CLANKER_LLM_MODEL_INVESTIGATOR", "CLANKER_LLM_MODEL_REVIEWER",
      ] : name => nonsensitive(aws_ssm_parameter.core[name].value)
      } == {
      CLANKER_LLM_PROVIDER           = "bedrock"
      CLANKER_LLM_MODEL_TRIAGE       = "us.anthropic.claude-haiku-5-5"
      CLANKER_LLM_MODEL_EXPLAINER    = "us.anthropic.claude-haiku-5-5"
      CLANKER_LLM_MODEL_AUTHOR       = "us.anthropic.claude-sonnet-5-5"
      CLANKER_LLM_MODEL_INVESTIGATOR = "us.anthropic.claude-sonnet-5-5"
      CLANKER_LLM_MODEL_REVIEWER     = "us.anthropic.claude-sonnet-5-5"
    }
    error_message = "The provider and the model of each role must be settings of the core."
  }

  assert {
    condition = (
      length(aws_ssm_parameter.core) == 15 &&
      !contains(keys(aws_ssm_parameter.core), "OPENROUTER_API_KEY") &&
      aws_ssm_parameter.core["CLANKER_LLM_PROVIDER"].name == "/src/test/CLANKER_LLM_PROVIDER"
    )
    error_message = "Bedrock adds six settings below /src/test and no model key."
  }
}

# GetInferenceProfile gives a global. profile the model without a region and the model of
# the region of the stack.
run "a_global_profile_lets_the_core_invoke_the_model_without_a_region" {
  command = apply

  variables {
    bedrock_models = {
      triage       = "global.anthropic.claude-sonnet-5-5"
      explainer    = "global.anthropic.claude-sonnet-5-5"
      author       = "global.anthropic.claude-sonnet-5-5"
      investigator = "global.anthropic.claude-sonnet-5-5"
      reviewer     = "global.anthropic.claude-sonnet-5-5"
    }
  }

  override_data {
    target = data.aws_bedrock_inference_profile.model
    values = {
      models = [
        { model_arn = "arn:aws:bedrock:::foundation-model/anthropic.claude-sonnet-5-5" },
        { model_arn = "arn:aws:bedrock:us-west-2::foundation-model/anthropic.claude-sonnet-5-5" },
      ]
    }
  }

  assert {
    condition = [
      for statement in data.aws_iam_policy_document.core.statement :
      toset(statement.resources) if statement.sid == "InvokeTheModels"
      ] == [toset([
        "arn:aws:bedrock:us-west-2:123456789012:inference-profile/global.anthropic.claude-sonnet-5-5",
        "arn:aws:bedrock:::foundation-model/anthropic.claude-sonnet-5-5",
        "arn:aws:bedrock:us-west-2::foundation-model/anthropic.claude-sonnet-5-5",
    ])]
    error_message = "A global profile needs the profile, the model without a region and the model here."
  }
}

run "bedrock_models_and_a_model_key_fail_the_plan" {
  command = plan

  variables {
    model_api_key = "sk-or-v1-test-key-of-the-stack"
    bedrock_models = {
      triage       = "us.anthropic.claude-haiku-5-5"
      explainer    = "us.anthropic.claude-haiku-5-5"
      author       = "us.anthropic.claude-sonnet-5-5"
      investigator = "us.anthropic.claude-sonnet-5-5"
      reviewer     = "us.anthropic.claude-sonnet-5-5"
    }
  }

  expect_failures = [var.bedrock_models]
}

run "bedrock_models_name_every_role" {
  command = plan

  variables {
    bedrock_models = { author = "us.anthropic.claude-sonnet-5-5" }
  }

  expect_failures = [var.bedrock_models]
}

run "only_the_core_and_keycloak_decrypt_the_settings" {
  command = apply

  assert {
    condition = toset(flatten([
      for statement in data.aws_iam_policy_document.settings_key.statement : [
        for principal in statement.principals : principal.identifiers
      ] if contains(statement.actions, "kms:Decrypt") && statement.sid != "HostsReadTheirInputs"
      ])) == toset([
      "arn:aws:iam::123456789012:role/admin/operator",
      "arn:aws:iam::123456789012:role/clanker-test-core",
      "arn:aws:iam::123456789012:role/clanker-test-keycloak-execution",
    ])
    error_message = "Only the operator, the core and Keycloak may decrypt with the key, besides the hosts."
  }

  # The hosts of the environment decrypt only the inputs of the host packs, and only through
  # Parameter Store: a role of another path or account, or another parameter, matches none
  # of the conditions.
  assert {
    condition = anytrue([
      for statement in data.aws_iam_policy_document.settings_key.statement :
      statement.sid == "HostsReadTheirInputs" && toset(statement.actions) == toset(["kms:Decrypt"]) &&
      toset([
        for condition in statement.condition : jsonencode([condition.test, condition.variable, condition.values])
        ]) == toset([
        jsonencode(["ArnLike", "aws:PrincipalArn", ["arn:aws:iam::123456789012:role/clanker-workload/test/clanker-test-*-host"]]),
        jsonencode(["StringEquals", "kms:CallerAccount", ["123456789012"]]),
        jsonencode(["StringEquals", "kms:ViaService", ["ssm.us-west-2.amazonaws.com"]]),
        jsonencode(["StringLike", "kms:EncryptionContext:PARAMETER_ARN", ["arn:aws:ssm:us-west-2:123456789012:parameter/clanker-host/test/*/inputs/*"]]),
      ])
    ])
    error_message = "The hosts of the environment may decrypt only the inputs of the host packs, through Parameter Store."
  }

  assert {
    condition = anytrue([
      for statement in data.aws_iam_policy_document.settings_key.statement :
      statement.sid == "CoreWritesTheInputsOfTheHosts" &&
      toset(statement.actions) == toset(["kms:Encrypt", "kms:GenerateDataKey"]) && anytrue([
        for condition in statement.condition :
        condition.variable == "kms:EncryptionContext:PARAMETER_ARN" &&
        toset(condition.values) == toset(["arn:aws:ssm:us-west-2:123456789012:parameter/clanker-host/test/*/inputs/*"])
      ])
    ])
    error_message = "The core may encrypt with the key only the inputs of the host packs."
  }

  assert {
    condition = alltrue([
      for statement in data.aws_iam_policy_document.settings_key.statement :
      length(setintersection(toset(statement.actions), toset([
        "kms:*", "kms:CreateGrant", "kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey",
        "kms:ReEncryptFrom", "kms:ReEncryptTo",
      ]))) == 0
      if anytrue([
        for principal in statement.principals :
        contains(principal.identifiers, "arn:aws:iam::123456789012:root")
      ])
    ])
    error_message = "The account may manage the key but not use it."
  }

  assert {
    condition = alltrue([
      for statement in data.aws_iam_policy_document.settings_key.statement :
      anytrue([
        for condition in statement.condition :
        condition.variable == "kms:ViaService" &&
        toset(condition.values) == toset(["ssm.us-west-2.amazonaws.com"])
      ])
      if contains(statement.actions, "kms:Decrypt")
    ])
    error_message = "The key may decrypt only through Parameter Store."
  }

  assert {
    condition = anytrue([
      for statement in data.aws_iam_policy_document.settings_key.statement :
      statement.sid == "KeycloakReadsItsOwnSettings" && anytrue([
        for condition in statement.condition :
        condition.variable == "kms:EncryptionContext:PARAMETER_ARN" &&
        toset(condition.values) ==
        toset(["arn:aws:ssm:us-west-2:123456789012:parameter/src/test/idp/*"])
      ])
    ])
    error_message = "Keycloak may decrypt only its own settings."
  }

  assert {
    condition = (
      aws_kms_key.settings.deletion_window_in_days == 7 &&
      aws_kms_key.settings.policy == data.aws_iam_policy_document.settings_key.json
    )
    error_message = "The key must have its policy and a deletion window of 7 days."
  }
}

run "the_core_role_has_only_its_statements" {
  command = apply

  assert {
    condition = {
      for statement in data.aws_iam_policy_document.core.statement :
      statement.sid => {
        actions   = toset(statement.actions)
        resources = toset(statement.resources)
      }
      } == {
      ReadTheSettings = {
        actions = toset(["ssm:GetParametersByPath"])
        resources = toset([
          "arn:aws:ssm:us-west-2:123456789012:parameter/src/test",
          "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/*",
        ])
      }
      DecryptTheSettings = {
        actions   = toset(["kms:Decrypt"])
        resources = toset(["arn:aws:kms:us-west-2:123456789012:key/test"])
      }
      AssumeTheAgentRoles = {
        actions   = toset(["sts:AssumeRole", "sts:TagSession"])
        resources = toset(["arn:aws:iam::123456789012:role/clanker/clanker-test-*"])
      }
      StartRunners = {
        actions = toset(["ecs:RunTask"])
        resources = toset([
          "arn:aws:ecs:us-west-2:123456789012:task-definition/clanker-test-runner:*",
        ])
      }
      WatchAndStopRunners = {
        actions   = toset(["ecs:DescribeTasks", "ecs:StopTask", "ecs:TagResource"])
        resources = toset(["arn:aws:ecs:us-west-2:123456789012:task/clanker-test/*"])
      }
      PassTheRunnerExecutionRole = {
        actions   = toset(["iam:PassRole"])
        resources = toset(["arn:aws:iam::123456789012:role/clanker-test-runner-execution"])
      }
      ReadTheReasonsOfDenials = {
        actions   = toset(["iam:GetRequestAuthorizationDetails", "sts:DecodeAuthorizationMessage"])
        resources = toset(["*"])
      }
      RehearseTheAppliesOfThisEnvironment = {
        actions = toset(["iam:SimulatePrincipalPolicy"])
        resources = toset([
          "arn:aws:iam::123456789012:role/clanker/clanker-test-applier-10-network",
          "arn:aws:iam::123456789012:role/clanker/clanker-test-applier-20-cluster",
          "arn:aws:iam::123456789012:role/clanker/clanker-test-applier-30-data",
          "arn:aws:iam::123456789012:role/clanker/clanker-test-applier-40-platform",
          "arn:aws:iam::123456789012:role/clanker/clanker-test-applier-50-app",
        ])
      }
      ReadTheScopeOfThisEnvironment = {
        actions = toset(["iam:GetPolicy", "iam:GetPolicyVersion"])
        resources = toset([
          "arn:aws:iam::123456789012:policy/clanker-test-scope",
          "arn:aws:iam::123456789012:policy/clanker-test-scope-tags",
          "arn:aws:iam::123456789012:policy/clanker-test-scope-hosts",
        ])
      }
      ReadTheCallsOfTheApplies = {
        actions   = toset(["cloudtrail:LookupEvents"])
        resources = toset(["*"])
      }
      WriteTheInputsOfTheHosts = {
        actions = toset(["ssm:PutParameter", "ssm:DeleteParameter"])
        resources = toset([
          "arn:aws:ssm:us-west-2:123456789012:parameter/clanker-host/test/*/inputs/*",
        ])
      }
      EncryptTheInputsOfTheHosts = {
        actions   = toset(["kms:Encrypt", "kms:GenerateDataKey"])
        resources = toset(["arn:aws:kms:us-west-2:123456789012:key/test"])
      }
      WriteItsOwnSettings = {
        actions = toset(["ssm:PutParameter"])
        resources = toset([
          "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_APP_TOKEN",
          "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_BOT_TOKEN",
          "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_CHANNEL",
        ])
      }
      EncryptItsOwnSettings = {
        actions   = toset(["kms:Encrypt", "kms:GenerateDataKey"])
        resources = toset(["arn:aws:kms:us-west-2:123456789012:key/test"])
      }
    }
    error_message = "The role of the core must have exactly its fourteen statements."
  }

  assert {
    condition = anytrue([
      for statement in data.aws_iam_policy_document.core.statement :
      statement.sid == "StartRunners" && anytrue([
        for condition in statement.condition :
        condition.test == "ArnEquals" && condition.variable == "ecs:cluster" &&
        toset(condition.values) ==
        toset(["arn:aws:ecs:us-west-2:123456789012:cluster/clanker-test"])
      ])
    ])
    error_message = "The core may start runners only in its cluster."
  }

  assert {
    condition = anytrue([
      for statement in data.aws_iam_policy_document.core.statement :
      statement.sid == "PassTheRunnerExecutionRole" && anytrue([
        for condition in statement.condition :
        condition.variable == "iam:PassedToService" &&
        toset(condition.values) == toset(["ecs-tasks.amazonaws.com"])
      ])
    ])
    error_message = "The core may pass the execution role only to ECS tasks."
  }

  assert {
    condition = (
      aws_iam_role_policy.core.policy == data.aws_iam_policy_document.core.json &&
      output.core_role_arn == "arn:aws:iam::123456789012:role/clanker-test-core"
    )
    error_message = "The role of the core must carry the document; its ARN is the broker principal."
  }
}

# The core writes three settings itself (internal/ownsettings): the Slack app that an admin
# connects on the dashboard. Its rights to write and to encrypt name each of the three
# parameters, so it can change no other setting, and it cannot delete them.
run "the_core_writes_only_its_own_settings" {
  command = apply

  assert {
    condition = toset(keys(aws_ssm_parameter.written)) == toset([
      "CLANKER_SLACK_APP_TOKEN", "CLANKER_SLACK_BOT_TOKEN", "CLANKER_SLACK_CHANNEL",
      ]) && alltrue([
      for name, parameter in aws_ssm_parameter.written :
      parameter.name == "/src/test/${name}" && parameter.type == "SecureString" &&
      parameter.key_id == aws_kms_key.settings.arn &&
      parameter.value == "not set: the core writes this setting"
    ])
    error_message = "The stack must make the three settings of Slack with the placeholder of internal/ownsettings."
  }

  assert {
    condition = length(setintersection(
      toset(keys(aws_ssm_parameter.written)), toset(keys(aws_ssm_parameter.core)),
    )) == 0
    error_message = "A setting that the core writes itself must not get a value from the stack."
  }

  assert {
    condition = toset(flatten([
      for statement in data.aws_iam_policy_document.core.statement : statement.resources
      if length(setintersection(toset(statement.actions), toset([
        "ssm:PutParameter", "ssm:DeleteParameter", "ssm:DeleteParameters",
        "ssm:LabelParameterVersion", "ssm:*",
      ]))) > 0
      ])) == toset([
      "arn:aws:ssm:us-west-2:123456789012:parameter/clanker-host/test/*/inputs/*",
      "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_APP_TOKEN",
      "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_BOT_TOKEN",
      "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_CHANNEL",
    ])
    error_message = "Below /src/test the core may write only the three settings of Slack, besides the inputs of the hosts."
  }

  assert {
    condition = alltrue([
      for statement in data.aws_iam_policy_document.core.statement :
      !contains(statement.actions, "ssm:DeleteParameter")
      if anytrue([for resource in statement.resources : startswith(resource, "arn:aws:ssm:us-west-2:123456789012:parameter/src/")])
    ])
    error_message = "The core must not delete a setting: it writes the placeholder back."
  }

  assert {
    condition = alltrue([
      for sid, document in {
        EncryptItsOwnSettings    = data.aws_iam_policy_document.core
        CoreWritesItsOwnSettings = data.aws_iam_policy_document.settings_key
        } : anytrue([
          for statement in document.statement :
          statement.sid == sid &&
          toset(statement.actions) == toset(["kms:Encrypt", "kms:GenerateDataKey"]) &&
          toset([
            for condition in statement.condition :
            jsonencode([condition.test, condition.variable, sort(condition.values)])
            ]) == toset([
            jsonencode(["StringEquals", "kms:ViaService", ["ssm.us-west-2.amazonaws.com"]]),
            jsonencode(["StringEquals", "kms:EncryptionContext:PARAMETER_ARN", [
              "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_APP_TOKEN",
              "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_BOT_TOKEN",
              "arn:aws:ssm:us-west-2:123456789012:parameter/src/test/CLANKER_SLACK_CHANNEL",
            ]]),
          ])
      ])
    ])
    error_message = "The core may encrypt through Parameter Store only the three settings of Slack, in its policy and in the key policy."
  }

  assert {
    condition = anytrue([
      for statement in data.aws_iam_policy_document.settings_key.statement :
      statement.sid == "CoreWritesItsOwnSettings" && anytrue([
        for principal in statement.principals :
        toset(principal.identifiers) == toset(["arn:aws:iam::123456789012:role/clanker-test-core"])
      ])
    ])
    error_message = "Only the role of the core may encrypt its own settings with the key."
  }
}

run "keycloak_gets_every_variable_of_the_realm" {
  command = apply

  assert {
    condition = jsondecode(aws_ecs_task_definition.keycloak.container_definitions)[0].command == [
      file("keycloak-start.sh"), "keycloak-start", "CLANKER_ADMIN_EMAIL",
      "CLANKER_OIDC_CLIENT_SECRET", "CLANKER_PUBLIC_URL", "REALM_ADMIN_PASSWORD",
      "REALM_APPROVER_EMAIL", "REALM_APPROVER_PASSWORD",
    ]
    error_message = "The entry point must check each variable that the realm reads."
  }

  assert {
    condition = toset([
      for secret in jsondecode(aws_ecs_task_definition.keycloak.container_definitions)[0].secrets :
      secret.name
    ]) == toset(["CLANKER_OIDC_CLIENT_SECRET", "REALM_ADMIN_PASSWORD", "REALM_APPROVER_PASSWORD"])
    error_message = "The secrets of the realm must come from Parameter Store."
  }

  assert {
    condition = {
      for variable in jsondecode(
        aws_ecs_task_definition.keycloak.container_definitions
      )[0].environment :
      variable.name => variable.value if variable.name != "REALM_JSON"
      } == {
      CLANKER_ADMIN_EMAIL  = "admin@src-test-idp.example.com"
      CLANKER_PUBLIC_URL   = "https://src-test.example.com"
      KC_DB                = "dev-file"
      KC_HOSTNAME          = "https://src-test-idp.example.com"
      KC_HTTP_ENABLED      = "true"
      KC_PROXY_HEADERS     = "xforwarded"
      REALM_APPROVER_EMAIL = "approver@src-test-idp.example.com"
    }
    error_message = "Keycloak must run with its name, behind the proxy, with example addresses."
  }

  assert {
    condition = (
      aws_ecs_task_definition.keycloak.task_role_arn == null &&
      aws_ecs_service.keycloak.wait_for_steady_state &&
      aws_ecs_service.keycloak.deployment_circuit_breaker[0].enable &&
      aws_lb_target_group.keycloak.health_check[0].path ==
      "/realms/clanker/.well-known/openid-configuration"
    )
    error_message = "Keycloak must have no task role; the apply must wait until its realm answers."
  }
}

run "the_database_is_private_and_everything_can_be_removed" {
  command = apply

  assert {
    condition = (
      aws_db_instance.core.identifier == "clanker-test-core" &&
      aws_db_instance.core.engine == "postgres" && aws_db_instance.core.engine_version == "18" &&
      aws_db_instance.core.instance_class == "db.t4g.micro" &&
      aws_db_instance.core.storage_encrypted && !aws_db_instance.core.publicly_accessible &&
      !aws_db_instance.core.multi_az &&
      aws_db_instance.core.vpc_security_group_ids == toset([aws_security_group.database.id])
    )
    error_message = "The database must be a private, encrypted PostgreSQL 18 on db.t4g.micro."
  }

  assert {
    condition = (
      aws_db_instance.core.skip_final_snapshot && aws_db_instance.core.delete_automated_backups &&
      aws_ecr_repository.runner.force_delete &&
      aws_ecr_repository.runner.name == "clanker-test/runner" &&
      aws_kms_key.settings.deletion_window_in_days == 7 &&
      alltrue([for record in aws_route53_record.validation : record.allow_overwrite]) &&
      aws_cloudwatch_log_group.runner.retention_in_days == 7 &&
      aws_cloudwatch_log_group.keycloak.retention_in_days == 7
    )
    error_message = "A destroy must remove the database, the repository and the records."
  }
}

run "the_database_keeps_a_week_of_backups_and_refuses_a_delete" {
  command = apply

  assert {
    condition = (
      aws_db_instance.core.backup_retention_period == 7 && aws_db_instance.core.deletion_protection
    )
    error_message = "The database must keep 7 days of backups, with deletion protection."
  }
}

run "the_input_keeps_the_backups_longer" {
  command = apply

  variables {
    database_backup_days = 35
  }

  assert {
    condition     = aws_db_instance.core.backup_retention_period == 35
    error_message = "The input must set the days of the backups."
  }
}

run "the_input_adds_a_standby_in_a_second_zone" {
  command = apply

  variables {
    database_multi_az = true
  }

  assert {
    condition     = aws_db_instance.core.multi_az
    error_message = "The input must add a standby database in a second zone."
  }
}

run "the_backups_last_a_week_or_more" {
  command = plan

  variables {
    database_backup_days = 3
  }

  expect_failures = [var.database_backup_days]
}

run "the_database_has_its_own_parameters_and_grows_its_storage" {
  command = apply

  assert {
    condition = (
      aws_db_parameter_group.core.family == "postgres18" &&
      aws_db_parameter_group.core.name_prefix == "clanker-test-core-pg18-" &&
      aws_db_instance.core.parameter_group_name == aws_db_parameter_group.core.name
    )
    error_message = "The database must use its own parameter group of the family of PostgreSQL 18."
  }

  assert {
    condition = (
      { for parameter in aws_db_parameter_group.core.parameter : parameter.name => parameter.value } ==
      {
        tcp_keepalives_idle                 = "30"
        tcp_keepalives_interval             = "10"
        tcp_keepalives_count                = "3"
        idle_in_transaction_session_timeout = "60000"
        log_lock_waits                      = "1"
      }
    )
    error_message = "The parameter group must end a dead session within a minute, a stuck transaction after a minute, and log lock waits."
  }

  assert {
    condition = alltrue([
      for parameter in aws_db_parameter_group.core.parameter : parameter.apply_method == "immediate"
    ])
    error_message = "Each parameter must apply without a restart."
  }

  assert {
    condition = (
      aws_db_instance.core.allocated_storage == 20 &&
      aws_db_instance.core.max_allocated_storage == 100
    )
    error_message = "The storage must start at 20 GiB and grow by itself up to 100 GiB."
  }

  assert {
    condition = endswith(nonsensitive(aws_ssm_parameter.core["CLANKER_DATABASE_URL"].value),
    "/clanker?sslmode=require&options=-c%20statement_timeout%3D5min")
    error_message = "Each connection of the core must stop a statement after 5 minutes."
  }
}

run "the_alarms_watch_the_database_without_an_action" {
  command = apply

  assert {
    condition = (
      { for key, alarm in aws_cloudwatch_metric_alarm.database :
        alarm.alarm_name => "${alarm.metric_name} ${alarm.comparison_operator} ${alarm.threshold}"
      } ==
      {
        "clanker-test-database-free-storage"    = "FreeStorageSpace LessThanThreshold 1073741824"
        "clanker-test-database-cpu-credits"     = "CPUCreditBalance LessThanThreshold 20"
        "clanker-test-database-connections"     = "DatabaseConnections GreaterThanThreshold 20"
        "clanker-test-database-freeable-memory" = "FreeableMemory LessThanThreshold 104857600"
      }
    )
    error_message = "The alarms must watch the free storage, the CPU credits, the connections and the free memory."
  }

  assert {
    condition = alltrue([
      for alarm in aws_cloudwatch_metric_alarm.database :
      alarm.namespace == "AWS/RDS" && length(alarm.dimensions) == 1 &&
      alarm.dimensions["DBInstanceIdentifier"] == "clanker-test-core" &&
      alarm.period == 300 && alarm.evaluation_periods == 3 &&
      length(coalesce(alarm.alarm_actions, [])) == 0 && length(coalesce(alarm.ok_actions, [])) == 0
    ])
    error_message = "Each alarm must watch the database of the core for 15 minutes and have no action."
  }
}

run "a_production_database_is_a_db_t4g_small" {
  command = apply

  variables {
    database_instance_class = "db.t4g.small"
  }

  assert {
    condition     = aws_db_instance.core.instance_class == "db.t4g.small"
    error_message = "The input must choose the class of the database."
  }
}

run "the_database_has_one_of_the_two_offered_classes" {
  command = plan

  variables {
    database_instance_class = "db.r7g.large"
  }

  expect_failures = [var.database_instance_class]
}

run "a_missing_realm_variable_fails_the_plan" {
  command = plan

  variables {
    keycloak_realm = jsonencode({
      realm   = "clanker"
      clients = [{ clientId = "clanker", secret = "$${NOT_GIVEN}" }]
    })
  }

  expect_failures = [aws_ecs_task_definition.keycloak]
}

run "phase_two_starts_the_core_and_the_runners" {
  command = apply

  variables {
    runner_image_digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
    core_image_id       = "ami-0123456789abcdef0"
  }

  assert {
    condition = alltrue(flatten([
      for spec in aws_launch_template.core[0].tag_specifications : [
        for key, value in merge(var.required_tags, { clanker_env = "test" }) :
        spec.tags[key] == value
      ]
      ])) && toset([
      for spec in aws_launch_template.core[0].tag_specifications : spec.resource_type
    ]) == toset(["instance", "volume"])
    error_message = "The instance and the volume of the core must carry the required tags."
  }

  assert {
    condition = (
      aws_launch_template.core[0].metadata_options[0].http_tokens == "required" &&
      aws_launch_template.core[0].key_name == null &&
      aws_launch_template.core[0].image_id == "ami-0123456789abcdef0" &&
      aws_launch_template.core[0].instance_type == "t4g.small"
    )
    error_message = "The core must need IMDSv2 and have no key pair."
  }

  assert {
    condition = (
      length(aws_launch_template.core[0].block_device_mappings) == 1 &&
      aws_launch_template.core[0].block_device_mappings[0].device_name == "/dev/sda1" &&
      aws_launch_template.core[0].block_device_mappings[0].ebs[0].volume_type == "gp3"
    )
    error_message = "The root volume of the core, /dev/sda1, must be gp3 whatever the image names."
  }

  assert {
    condition = jsondecode(base64decode(aws_launch_template.core[0].user_data)) == {
      env            = "test"
      region         = var.region
      parameter_path = "/src/test"
    }
    error_message = "The user data of the core must hold the settings of this installation only."
  }

  assert {
    condition = (
      aws_autoscaling_group.core[0].min_size == 1 && aws_autoscaling_group.core[0].max_size == 1 &&
      aws_autoscaling_group.core[0].desired_capacity == 1 &&
      aws_autoscaling_group.core[0].health_check_type == "ELB" &&
      aws_autoscaling_group.core[0].target_group_arns == toset([aws_lb_target_group.core.arn])
    )
    error_message = "The core must be a group of one with the health check of the load balancer."
  }

  assert {
    condition = (
      aws_autoscaling_group.core[0].launch_template[0].version ==
      tostring(aws_launch_template.core[0].latest_version)
    )
    error_message = "Phase 2 must give the group the latest version of the launch template."
  }

  assert {
    condition = (
      aws_ecs_task_definition.runner[0].task_role_arn == null &&
      aws_ecs_task_definition.runner[0].execution_role_arn ==
      "arn:aws:iam::123456789012:role/clanker-test-runner-execution" &&
      aws_ecs_task_definition.runner[0].runtime_platform[0].cpu_architecture == "ARM64" &&
      jsondecode(aws_ecs_task_definition.runner[0].container_definitions)[0].image == join("", [
        "123456789012.dkr.ecr.us-west-2.amazonaws.com/clanker-test-runner@",
        "sha256:0000000000000000000000000000000000000000000000000000000000000001",
      ]) &&
      jsondecode(aws_ecs_task_definition.runner[0].container_definitions)[0].stopTimeout == 120
    )
    error_message = join(" ", ["The runner must have no task role, run the image by its digest",
    "on ARM64 and have the stop timeout of 120 seconds that Fargate allows at most."])
  }

  assert {
    condition = jsondecode(nonsensitive(aws_ssm_parameter.core["CLANKER_AWS_RUNNER"].value)) == {
      cluster         = "arn:aws:ecs:us-west-2:123456789012:cluster/clanker-test"
      task_definition = "arn:aws:ecs:us-west-2:123456789012:task-definition/clanker-test-runner:1"
      container       = "runner"
      subnets         = ["subnet-0123456789abcdef0", "subnet-0123456789abcdef1"]
      security_groups = ["sg-0123456789abcdef0"]
    }
    error_message = "CLANKER_AWS_RUNNER must have exactly the five fields of awsrunner.ParseConfig."
  }
}

# Phase 1 of an upgrade applies the stack of the new release with the image that runs. A
# change of the launch template, here its instance type, gives the template a new version,
# and the group stays on the version that it runs: no instance refresh until phase 2.
run "phase_one_of_an_upgrade_keeps_the_version_that_the_group_runs" {
  command = plan

  variables {
    runner_image_digest          = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
    core_image_id                = "ami-0123456789abcdef0"
    core_instance_type           = "t4g.medium"
    core_launch_template_version = "7"
  }

  assert {
    condition = (
      aws_launch_template.core[0].instance_type == "t4g.medium" &&
      aws_autoscaling_group.core[0].launch_template[0].version == "7"
    )
    error_message = "Phase 1 must keep the group on the version of the launch template that it runs."
  }
}

run "a_kept_version_of_the_launch_template_is_a_number" {
  command = plan

  variables {
    runner_image_digest          = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
    core_image_id                = "ami-0123456789abcdef0"
    core_launch_template_version = "$Latest"
  }

  expect_failures = [var.core_launch_template_version]
}

run "the_core_image_needs_the_runner_image" {
  command = plan

  variables {
    core_image_id = "ami-0123456789abcdef0"
  }

  expect_failures = [aws_launch_template.core]
}

# ECR counts images. The runner repository keeps the exact tag of the release that runs by
# a rule of its own, which no later rule can override, and the tagged images of the last
# releases by their push. Each repository expires untagged images a day after their push.
# No rule of the application matches a tagged image: the layer of the application deploys a
# version by its tag.
run "the_repositories_keep_the_images_that_run_and_expire_the_rest" {
  command = plan

  variables {
    runner_image_digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
    runner_image_tag    = "v0.5.0"
    core_image_id       = "ami-0123456789abcdef0"
  }

  assert {
    condition = jsondecode(aws_ecr_lifecycle_policy.runner.policy).rules == [
      {
        rulePriority = 1
        description  = "Keep the runner image of the release that runs"
        selection = {
          tagStatus      = "tagged"
          tagPatternList = ["v0.5.0"]
          countType      = "imageCountMoreThan"
          countNumber    = 1
        }
        action = { type = "expire" }
      },
      {
        rulePriority = 2
        description  = "Keep the runner images of the last 5 releases"
        selection = {
          tagStatus      = "tagged"
          tagPatternList = ["*"]
          countType      = "imageCountMoreThan"
          countNumber    = 5
        }
        action = { type = "expire" }
      },
      {
        rulePriority = 3
        description  = "Expire untagged images one day after their push"
        selection = {
          tagStatus   = "untagged"
          countType   = "sinceImagePushed"
          countUnit   = "days"
          countNumber = 1
        }
        action = { type = "expire" }
      },
    ]
    error_message = "The runner repository must keep the release that runs and the last 5."
  }

  assert {
    condition = (
      aws_ecr_lifecycle_policy.runner.repository == "clanker-test/runner" &&
      aws_ecr_lifecycle_policy.application.repository == "clanker-test/paperboat"
    )
    error_message = "Each repository of the environment must have its lifecycle policy."
  }

  assert {
    condition = jsondecode(aws_ecr_lifecycle_policy.application.policy).rules == [{
      rulePriority = 1
      description  = "Expire untagged images one day after their push"
      selection = {
        tagStatus   = "untagged"
        countType   = "sinceImagePushed"
        countUnit   = "days"
        countNumber = 1
      }
      action = { type = "expire" }
    }]
    error_message = "The application repository must expire only untagged images."
  }
}

run "phase_one_keeps_the_last_releases_without_a_tag_that_runs" {
  command = plan

  variables {
    runner_releases_kept = 8
  }

  assert {
    condition = [
      for rule in jsondecode(aws_ecr_lifecycle_policy.runner.policy).rules :
      [rule.rulePriority, rule.selection.tagStatus, rule.selection.countNumber]
    ] == [[2, "tagged", 8], [3, "untagged", 1]]
    error_message = "Without runner_image_tag the runner must keep the last releases only."
  }
}

run "the_runner_repository_keeps_two_releases_or_more" {
  command = plan

  variables {
    runner_releases_kept = 1
  }

  expect_failures = [var.runner_releases_kept]
}

run "the_runner_tag_that_runs_is_a_release" {
  command = plan

  variables {
    runner_image_tag = "*"
  }

  expect_failures = [var.runner_image_tag]
}
