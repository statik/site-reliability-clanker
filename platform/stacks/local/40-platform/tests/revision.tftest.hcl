# The output of the revision of the inputs of the packs, which the core compares with the
# revision of its settings at each start (docs/PACKS.md D.4). The run applies with mock
# Kubernetes and Helm providers. All values are fakes.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  env_name                = "local"
  state_location          = "/test-state"
  packs                   = ["connect"]
  postgres_host           = "postgres.clanker-data.svc.cluster.local"
  postgres_port           = 5432
  postgres_sslmode        = "disable"
  postgres_admin_password = "test-admin-password"
  rwx_storage_class       = "shared-rwx"
  shared_fs_capacity_gb   = 1
  public_address          = "localhost:8088"
}

run "the_root_reports_the_revision_of_the_inputs_that_it_wrote" {
  command = apply

  variables {
    pack_inputs          = { connect = { license-file = "fake-licence-text" } }
    pack_inputs_revision = { connect = 12345 }
  }

  override_data {
    target = data.terraform_remote_state.data
    values = {
      outputs = {
        postgres_host             = "postgres.clanker-data.svc.cluster.local"
        postgres_port             = 5432
        postgres_sslmode          = "disable"
        postgres_admin_secret_ref = "clanker-data/postgres-admin"
        rwx_storage_class         = "shared-rwx"
        data_namespace            = "clanker-data"
      }
    }
  }

  override_data {
    target = data.kubernetes_secret_v1.postgres_admin
    values = { data = { password = "test-admin-password" } }
  }

  assert {
    condition     = length(output.pack_inputs_revision) == 1 && output.pack_inputs_revision["connect"] == 12345
    error_message = "The output pack_inputs_revision must be the revision that the apply wrote, which the core compares with its settings."
  }
}

run "a_pack_whose_secret_another_tool_supplies_has_no_revision" {
  command = apply

  variables {
    packs                = ["connect", "harbor"]
    pack_inputs          = { connect = { license-file = "fake-licence-text" }, harbor = { token = "fake" } }
    pack_inputs_revision = { connect = 12345, harbor = 678 }
  }

  override_module {
    target = module.drift
    outputs = {
      ignore_labels      = []
      ignore_annotations = []
      platform = {
        namespace_labels      = {}
        namespace_annotations = {}
        external_secrets      = ["harbor/harbor-inputs"]
      }
    }
  }

  override_data {
    target = data.terraform_remote_state.data
    values = {
      outputs = {
        postgres_host             = "postgres.clanker-data.svc.cluster.local"
        postgres_port             = 5432
        postgres_sslmode          = "disable"
        postgres_admin_secret_ref = "clanker-data/postgres-admin"
        rwx_storage_class         = "shared-rwx"
        data_namespace            = "clanker-data"
      }
    }
  }

  override_data {
    target = data.kubernetes_secret_v1.postgres_admin
    values = { data = { password = "test-admin-password" } }
  }

  assert {
    condition     = length(output.pack_inputs_revision) == 1 && output.pack_inputs_revision["connect"] == 12345
    error_message = "A pack whose Secret another tool supplies must have no revision, so that the core opens no work item of new inputs for it."
  }
}
