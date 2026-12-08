# The root module of 20-cluster: the node defaults, the access entries, the CA output and
# the path of the runners to the API server. All ARNs, IDs and ranges are fakes.

mock_provider "aws" {
  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }

  mock_data "aws_caller_identity" {
    defaults = { account_id = "000000000000" }
  }

  mock_data "aws_default_tags" {
    defaults = {
      tags = { clanker_env = "test-env", clanker_layer = "20-cluster", clanker_ttl = "168" }
    }
  }

  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }

  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::000000000000:role/clanker-workload/test-role" }
  }

  mock_resource "aws_eks_cluster" {
    defaults = {
      certificate_authority = [{ data = "dGVzdA==" }]
    }
  }

  mock_resource "aws_launch_template" {
    defaults = { id = "lt-00000000", latest_version = 1 }
  }

  mock_data "aws_vpc" {
    defaults = {
      cidr_block_associations = [
        { association_id = "vpc-cidr-assoc-0000000a", cidr_block = "10.0.0.0/16", state = "associated" },
        { association_id = "vpc-cidr-assoc-0000000b", cidr_block = "100.70.0.0/16", state = "associated" },
      ]
    }
  }
}

override_data {
  target = data.terraform_remote_state.bootstrap
  values = {
    outputs = {
      clanker_ttl        = "168"
      workload_role_path = "/clanker-workload/"
      permission_guard   = "arn:aws:iam::000000000000:policy/test-boundary"
      identities = {
        observer              = "arn:aws:iam::000000000000:role/clanker/test-observer"
        planner               = "arn:aws:iam::000000000000:role/clanker/test-planner"
        debugger              = "arn:aws:iam::000000000000:role/clanker/test-debugger"
        runbook               = "arn:aws:iam::000000000000:role/clanker/test-runbook"
        "applier-30-data"     = "arn:aws:iam::000000000000:role/clanker/test-applier-30"
        "applier-40-platform" = "arn:aws:iam::000000000000:role/clanker/test-applier-40"
        "applier-50-app"      = "arn:aws:iam::000000000000:role/clanker/test-applier-50"
      }
    }
  }
}

override_data {
  target = data.terraform_remote_state.network
  values = {
    outputs = {
      network_id         = "vpc-0000000a"
      private_subnet_ids = ["subnet-0000000a", "subnet-0000000b"]
    }
  }
}

variables {
  env_name           = "test-env"
  state_location     = "test-state"
  region             = "us-east-1"
  kubernetes_version = "1.36"
  node_image_version = ""
  node_count         = 2
}

run "graviton_nodes_by_default" {
  command = plan

  assert {
    condition     = var.node_ami_type == "AL2023_ARM_64_STANDARD" && var.node_size == "t4g.medium"
    error_message = "The defaults must be Graviton nodes: AL2023_ARM_64_STANDARD on t4g.medium."
  }
}

# applier-20-cluster may attach only this ARN of the policies of 00-bootstrap
# (OnlyThePoliciesOfTheCluster), so the name must be the one that 00-bootstrap gives it.
# node_group.tftest.hcl checks that the module attaches it to each role.
run "the_roles_get_the_scope_policy_of_00_bootstrap" {
  command = plan

  assert {
    condition = (
      local.workload_scope_arn ==
      "arn:aws:iam::000000000000:policy/clanker-test-env-scope-workload"
    )
    error_message = "The roles of the cluster must get clanker-<env>-scope-workload of 00-bootstrap."
  }
}

run "no_operator_entry_without_an_operator" {
  command = plan

  assert {
    condition     = length(local.operator_entry) == 0
    error_message = "An empty operator_principal_arn must not make an access entry."
  }
}

run "operator_is_a_cluster_admin" {
  command = plan

  variables {
    operator_principal_arn = "arn:aws:iam::000000000000:role/test-path/test-operator"
  }

  assert {
    condition = (
      local.operator_entry["operator"].principal_arn == var.operator_principal_arn
      && local.operator_entry["operator"].policy == "AmazonEKSClusterAdminPolicy"
      && length(local.operator_entry["operator"].namespaces) == 0
    )
    error_message = "The operator must get a cluster-wide AmazonEKSClusterAdminPolicy entry."
  }
}

run "operator_session_arn_is_refused" {
  command = plan

  variables {
    operator_principal_arn = "arn:aws:sts::000000000000:assumed-role/test-operator/test-session"
  }

  expect_failures = [var.operator_principal_arn]
}

run "runbook_has_only_its_kubernetes_group" {
  command = plan

  assert {
    condition = (
      local.access_entries["runbook"].principal_arn == "arn:aws:iam::000000000000:role/clanker/test-runbook"
      && local.access_entries["runbook"].kubernetes_groups == ["clanker-runbook"]
      && !contains(keys(local.access_entries["runbook"]), "policy")
    )
    error_message = "The runbook role must map to the group clanker-runbook with no access policy."
  }
}

run "debugger_has_only_its_kubernetes_group" {
  command = plan

  assert {
    condition = (
      local.access_entries["debugger"].principal_arn == "arn:aws:iam::000000000000:role/clanker/test-debugger"
      && local.access_entries["debugger"].kubernetes_groups == ["clanker-debugger"]
      && !contains(keys(local.access_entries["debugger"]), "policy")
    )
    error_message = "The debugger role must map to the group clanker-debugger with no access policy."
  }
}

run "runners_reach_the_api_from_the_network" {
  command = plan

  assert {
    condition = (
      toset(keys(aws_vpc_security_group_ingress_rule.api_from_network)) ==
      toset(["10.0.0.0/16", "100.70.0.0/16"])
    )
    error_message = "Each address range of the network must reach the API server."
  }

  assert {
    condition = alltrue([
      for rule in values(aws_vpc_security_group_ingress_rule.api_from_network) :
      rule.ip_protocol == "tcp" && rule.from_port == 443 && rule.to_port == 443
    ])
    error_message = "The rules must admit TCP port 443 only."
  }
}

# A Go test of cmd/clanker checks that the layer gives the module no public endpoint.
run "without_the_inputs_of_the_home_stack_only_the_network_reaches_the_api" {
  command = plan

  assert {
    condition = (
      length(aws_vpc_security_group_ingress_rule.api_from_range) == 0 &&
      length(aws_vpc_security_group_ingress_rule.api_from_group) == 0
    )
    error_message = "Without the inputs of the home stack there must be no other rule."
  }
}

# The paths of people and of the control plane that the home stack gives. A range of the
# network has its rule already, and AWS refuses a second rule with the same range.
run "access_ranges_and_groups_reach_the_api" {
  command = plan

  variables {
    cluster_api_cidrs              = ["192.168.40.0/24", "10.0.0.0/16"]
    cluster_api_security_group_ids = ["sg-0000000c", "sg-0000000d", "sg-0000000e"]
  }

  assert {
    condition = (
      toset(keys(aws_vpc_security_group_ingress_rule.api_from_range)) ==
      toset(["192.168.40.0/24"]) &&
      toset(keys(aws_vpc_security_group_ingress_rule.api_from_network)) ==
      toset(["10.0.0.0/16", "100.70.0.0/16"])
    )
    error_message = "Each access range outside the network must get one rule, and only one."
  }

  assert {
    condition = (
      toset(keys(aws_vpc_security_group_ingress_rule.api_from_group)) ==
      toset(["sg-0000000c", "sg-0000000d", "sg-0000000e"]) &&
      alltrue([
        for rule in values(aws_vpc_security_group_ingress_rule.api_from_group) :
        rule.ip_protocol == "tcp" && rule.from_port == 443 && rule.to_port == 443
      ]) &&
      alltrue([
        for rule in values(aws_vpc_security_group_ingress_rule.api_from_range) :
        rule.ip_protocol == "tcp" && rule.from_port == 443 && rule.to_port == 443
      ])
    )
    error_message = "The groups of the core, the runners and the router must reach port 443."
  }
}

run "an_access_range_with_host_bits_is_refused" {
  command = plan

  variables {
    cluster_api_cidrs = ["192.168.40.1/24"]
  }

  expect_failures = [var.cluster_api_cidrs]
}

run "a_group_that_is_not_an_id_is_refused" {
  command = plan

  variables {
    cluster_api_security_group_ids = ["core"]
  }

  expect_failures = [var.cluster_api_security_group_ids]
}

run "the_ca_is_an_output_that_is_not_sensitive" {
  command = apply

  assert {
    condition     = output.cluster_certificate_authority_data == "dGVzdA=="
    error_message = "The CA must be in an output in base64, as EKS gives it."
  }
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
      clanker_layer = "20-cluster"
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
      clanker_layer = "20-cluster"
      clanker_ttl   = "168"
    }
    error_message = "A clanker_* tag must win over a required tag with the same key."
  }
}

run "without_required_tags_the_default_tags_are_the_clanker_tags" {
  command = plan

  assert {
    condition = local.default_tags == {
      clanker_env = "test-env", clanker_layer = "20-cluster", clanker_ttl = "168"
    }
    error_message = "Without required tags the default tags must be the three clanker_* tags."
  }
}
