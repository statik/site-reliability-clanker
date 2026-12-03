# The rights of the runbook identity in 40-platform on AWS. All IDs are fakes.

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

run "the_runbook_group_has_the_rights_of_the_local_runbook_identity" {
  command = plan

  assert {
    condition = (
      kubernetes_role_v1.runbook["paperboat"].metadata[0].namespace == "paperboat"
      && length(kubernetes_role_v1.runbook["paperboat"].rule) == 3
      && kubernetes_role_v1.runbook["paperboat"].rule[0].api_groups == toset(["apps"])
      && kubernetes_role_v1.runbook["paperboat"].rule[0].resources == toset(["deployments"])
      && kubernetes_role_v1.runbook["paperboat"].rule[0].verbs == toset([
        "get", "list", "watch", "patch",
      ])
      && kubernetes_role_v1.runbook["paperboat"].rule[1].api_groups == toset([""])
      && kubernetes_role_v1.runbook["paperboat"].rule[1].resources == toset(["pods", "pods/log"])
      && kubernetes_role_v1.runbook["paperboat"].rule[1].verbs == toset(["get", "list"])
    )
    error_message = "The runbook role must have the rules of the local target, in the application namespace."
  }

  assert {
    condition = (
      kubernetes_role_v1.runbook["paperboat"].rule[2].api_groups == toset([""])
      && kubernetes_role_v1.runbook["paperboat"].rule[2].resources == toset(["pods/exec"])
      && kubernetes_role_v1.runbook["paperboat"].rule[2].resource_names == toset(["paperboat-data-0"])
      && kubernetes_role_v1.runbook["paperboat"].rule[2].verbs == toset(["create", "get"])
    )
    error_message = "The runbook role may exec only into the data pod <name>-data-0 of the pack."
  }

  assert {
    condition = (
      kubernetes_role_binding_v1.runbook["paperboat"].metadata[0].namespace == "paperboat"
      && kubernetes_role_binding_v1.runbook["paperboat"].role_ref[0].kind == "Role"
      && kubernetes_role_binding_v1.runbook["paperboat"].role_ref[0].name == "clanker-runbook"
      && length(kubernetes_role_binding_v1.runbook["paperboat"].subject) == 1
      && kubernetes_role_binding_v1.runbook["paperboat"].subject[0].kind == "Group"
      && kubernetes_role_binding_v1.runbook["paperboat"].subject[0].name == "clanker-runbook"
    )
    error_message = "Only the group clanker-runbook of 20-cluster may get the runbook role."
  }
}

run "the_debugger_group_can_only_view_the_application_namespace" {
  command = plan

  assert {
    condition = (
      kubernetes_role_binding_v1.debugger["paperboat"].metadata[0].namespace == "paperboat"
      && kubernetes_role_binding_v1.debugger["paperboat"].role_ref[0].kind == "ClusterRole"
      && kubernetes_role_binding_v1.debugger["paperboat"].role_ref[0].name == "view"
      && length(kubernetes_role_binding_v1.debugger["paperboat"].subject) == 1
      && kubernetes_role_binding_v1.debugger["paperboat"].subject[0].kind == "Group"
      && kubernetes_role_binding_v1.debugger["paperboat"].subject[0].name == "clanker-debugger"
    )
    error_message = "The group clanker-debugger of 20-cluster must get view in the application namespace, as the local debugger does."
  }
}

run "each_pack_gets_the_rights_of_the_identities_in_its_namespace" {
  command = plan

  variables {
    packs = ["paperboat", "harbor"]
  }

  assert {
    condition = (
      kubernetes_role_binding_v1.debugger["harbor"].metadata[0].namespace == "harbor"
      && kubernetes_role_binding_v1.runbook["harbor"].metadata[0].namespace == "harbor"
      && kubernetes_role_v1.runbook["harbor"].metadata[0].namespace == "harbor"
      && kubernetes_role_binding_v1.debugger["paperboat"].metadata[0].namespace == "paperboat"
      && output.targets["harbor"].application == "harbor"
      && output.targets["paperboat"].application == "paperboat"
    )
    error_message = "The rights of the identities and the targets must follow each pack."
  }
}
