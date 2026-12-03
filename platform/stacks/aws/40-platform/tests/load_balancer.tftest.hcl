# The load balancer of the Envoy Service in 40-platform. All IDs are fakes.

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

variables {
  env_name       = "test-env"
  state_location = "test-state"
  region         = "us-east-1"
  packs          = ["paperboat"]
}

run "load_balancer_is_an_internal_nlb_in_the_private_subnets" {
  command = plan

  # The whole map, so that an extra annotation such as aws-load-balancer-scheme, which only
  # the AWS Load Balancer Controller reads, also fails the run.
  assert {
    condition = local.service_annotations == {
      "service.beta.kubernetes.io/aws-load-balancer-type"     = "nlb"
      "service.beta.kubernetes.io/aws-load-balancer-internal" = "true"
      "service.beta.kubernetes.io/aws-load-balancer-subnets"  = "subnet-0000000a,subnet-0000000b"
      "service.beta.kubernetes.io/aws-load-balancer-additional-resource-tags" = join(",", [
        "clanker_env=test-env", "clanker_layer=40-platform", "clanker_ttl=168",
      ])
      "service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled" = "true"
    }
    error_message = "The Envoy Service must ask for an internal NLB with cross-zone load balancing."
  }
}

# The module that waits for the address runs a script with aws and kubectl in an apply, so
# the runs replace it with its output. tests/service_address.tftest.hcl plans the module.
run "public_address_is_the_dns_name_of_the_load_balancer" {
  command = apply

  # The destroy-time step of the claim runs `clanker claim release` against a cluster.
  override_module {
    target = module.platform.module.pack.module.claim
  }

  override_module {
    target  = module.load_balancer
    outputs = { address = "internal-test.elb.example.com" }
  }

  assert {
    condition     = output.public_address == "internal-test.elb.example.com"
    error_message = "public_address must be the DNS name from the Envoy Service."
  }

  assert {
    condition     = output.gateway_name == "clanker" && output.gateway_namespace == "clanker-gateway"
    error_message = "The Gateway is clanker in clanker-gateway."
  }
}

# A later plan reads the Service. A Service that lost its address fails the plan.
run "an_envoy_service_without_an_address_fails_the_plan" {
  command = plan

  override_module {
    target  = module.load_balancer
    outputs = { address = "" }
  }

  expect_failures = [output.public_address]
}

# The provider block names local.default_tags. A mocked provider does not read the provider
# block, so these runs check the local, and a Go test of cmd/clanker checks that the
# provider block of each layer names it. The tag keys and values are fakes.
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
      clanker_layer = "40-platform"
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
      clanker_layer = "40-platform"
      clanker_ttl   = "168"
    }
    error_message = "A clanker_* tag must win over a required tag with the same key."
  }
}

run "without_required_tags_the_default_tags_are_the_clanker_tags" {
  command = plan

  assert {
    condition = local.default_tags == {
      clanker_env = "test-env", clanker_layer = "40-platform", clanker_ttl = "168"
    }
    error_message = "Without required tags the default tags must be the three clanker_* tags."
  }
}

# The service controller of EKS makes the load balancer with the role of the cluster, so
# the provider default tags do not reach it: the tags annotation carries them.
run "load_balancer_carries_the_default_tags" {
  command = plan

  variables {
    required_tags = { team = "test-team-value", clanker_env = "must-not-win" }
  }

  assert {
    condition = one([
      for key, value in local.service_annotations : value
      if endswith(key, "/aws-load-balancer-additional-resource-tags")
    ]) == "clanker_env=test-env,clanker_layer=40-platform,clanker_ttl=168,team=test-team-value"
    error_message = "The tags annotation must carry the default tags, with the clanker_* tags."
  }
}

run "a_tag_with_a_comma_is_refused" {
  command = plan

  variables {
    required_tags = { team = "one,two" }
  }

  expect_failures = [var.required_tags]
}

run "a_tag_key_with_an_equals_sign_is_refused" {
  command = plan

  variables {
    required_tags = { "team=x" = "test-team-value" }
  }

  expect_failures = [var.required_tags]
}

# The step before the destroy of the claim of a pack reaches the EKS cluster of 20-cluster.
run "the_claim_step_reaches_the_cluster_of_20_cluster" {
  command = plan

  assert {
    condition = local.claim_release == {
      eks = {
        cluster = "clanker-test-env"
        region  = "us-east-1"
        server  = "https://cluster.example.com"
        ca_data = "dGVzdC1jYQ=="
      }
    }
    error_message = "The claim step must name the EKS cluster, its region, its endpoint and its CA."
  }
}
