# A plan of 40-platform on AWS that adds or removes a pack must read the Envoy Service at
# plan time (#360). The address of the load balancer, the record *.<app_domain> and the
# output public_address then show no change, and the guard of a pack work item accepts the
# plan. The first run applies, so the provisioner of module.load_balancer runs the real wait
# script: aws-pack-plan-check.sh puts the kubectl of stand-in/ on PATH for it. That is why this
# file is not in tests/ of the layer. All IDs and names are fakes.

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

# The Service as the AWS service controller leaves it: the DNS name of the NLB in its status.
override_data {
  target = module.load_balancer.data.kubernetes_service_v1.this
  values = {
    status = [{
      load_balancer = [{
        ingress = [{ hostname = "internal-test.elb.example.com", ip = "", ip_mode = "" }]
      }]
    }]
  }
}

# A collector, as on the live environment: a new pack changes its configuration too.
variables {
  env_name           = "test-env"
  state_location     = "test-state"
  region             = "us-east-1"
  packs              = ["paperboat", "nginx"]
  dns_zone_id        = "Z00000000000TEST"
  app_domain         = "src-test-env.example.test"
  collector_endpoint = "http://core.example.test:7070/otlp"
  collector_token    = "test-token"
}

run "the_first_apply_waits_and_reads_the_address" {
  command = apply

  assert {
    condition     = output.public_address == "internal-test.elb.example.com"
    error_message = "The first apply must give public_address the DNS name of the NLB."
  }
}

run "a_plan_that_adds_a_pack_keeps_the_address" {
  command = plan

  variables {
    packs = ["paperboat", "nginx", "jupyterhub"]
  }

  assert {
    condition     = module.load_balancer.address == "internal-test.elb.example.com"
    error_message = "The plan must read the Envoy Service, not wait for the apply."
  }

  assert {
    condition     = one(aws_route53_record.apps[0].alias).name == "internal-test.elb.example.com"
    error_message = "The record of the packs must keep its alias."
  }

  assert {
    condition     = output.public_address == "internal-test.elb.example.com"
    error_message = "public_address must keep its value."
  }
}

run "a_plan_that_removes_a_pack_keeps_the_address" {
  command = plan

  variables {
    packs = ["paperboat"]
  }

  assert {
    condition     = module.load_balancer.address == "internal-test.elb.example.com"
    error_message = "The plan must read the Envoy Service, not wait for the apply."
  }

  assert {
    condition     = one(aws_route53_record.apps[0].alias).name == "internal-test.elb.example.com"
    error_message = "The record of the packs must keep its alias."
  }

  assert {
    condition     = output.public_address == "internal-test.elb.example.com"
    error_message = "public_address must keep its value."
  }
}
