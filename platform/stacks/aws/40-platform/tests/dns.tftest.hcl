# The record of the host names of the packs (dns.tf). All IDs and names are fakes.

mock_provider "aws" {}
mock_provider "kubernetes" {}
mock_provider "helm" {}

override_data {
  target = data.terraform_remote_state.bootstrap
  values = { outputs = { clanker_ttl = "168" } }
}

override_data {
  target = data.terraform_remote_state.network
  values = { outputs = { private_subnet_ids = ["subnet-0000000a", "subnet-0000000b"] } }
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
      postgres_host             = "db.example.com"
      postgres_port             = 5432
      postgres_sslmode          = "require"
      postgres_admin_secret_ref = "test-secret"
      rwx_storage_class         = "efs-rwx"
      shared_fs_capacity_gb     = 5
    }
  }
}

override_data {
  target = data.aws_secretsmanager_secret_version.postgres_admin
  values = { secret_string = "{\"password\":\"test-password\"}" }
}

override_data {
  target = data.aws_lb_hosted_zone_id.envoy
  values = { id = "ZNLBTEST" }
}

# The module that waits for the address runs a script with aws and kubectl in an apply.
override_module {
  target  = module.load_balancer
  outputs = { address = "internal-test.elb.example.com" }
}

variables {
  env_name       = "test-env"
  state_location = "test-state"
  region         = "us-east-1"
  packs          = ["paperboat", "nginx"]
}

run "no_record_and_one_pack_without_a_zone" {
  command = apply

  # The destroy-time step of the claim runs `clanker claim release` against a cluster.
  override_module {
    target = module.platform.module.pack.module.claim
  }

  assert {
    condition     = length(aws_route53_record.apps) == 0 && output.app_domain == ""
    error_message = "Without dns_zone_id there is no record and no domain for the packs."
  }
}

run "one_record_for_every_name_below_the_domain" {
  command = apply

  # The destroy-time step of the claim runs `clanker claim release` against a cluster.
  override_module {
    target = module.platform.module.pack.module.claim
  }

  variables {
    dns_zone_id = "Z00000000000TEST"
    app_domain  = "src-test-env.example.test"
  }

  assert {
    condition = (
      length(aws_route53_record.apps) == 1 &&
      aws_route53_record.apps[0].zone_id == "Z00000000000TEST" &&
      aws_route53_record.apps[0].name == "*.src-test-env.example.test" &&
      aws_route53_record.apps[0].type == "A"
    )
    error_message = "The record must be the A record *.<app_domain> in the zone of the installation."
  }

  assert {
    condition = (
      one(aws_route53_record.apps[0].alias).name == "internal-test.elb.example.com" &&
      one(aws_route53_record.apps[0].alias).zone_id == "ZNLBTEST" &&
      !one(aws_route53_record.apps[0].alias).evaluate_target_health
    )
    error_message = "The record must be an alias for the load balancer of Envoy."
  }

  assert {
    condition     = output.app_domain == "src-test-env.example.test"
    error_message = "The output app_domain gives the packs their host names."
  }
}

run "a_zone_needs_the_domain_of_the_packs" {
  command = plan

  variables {
    dns_zone_id = "Z00000000000TEST"
  }

  expect_failures = [var.app_domain]
}
