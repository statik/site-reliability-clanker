# The Secret <name>-inputs of modules/shared/platform: the inputs that a person gives when a
# pack is installed. The runs apply with mock Kubernetes and Helm providers. All values are
# fakes.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  app_name                = "harbor"
  env_name                = "local"
  postgres_host           = "db.example.com"
  postgres_port           = 5432
  postgres_sslmode        = "require"
  postgres_admin_password = "test-admin-password"
  rwx_storage_class       = "shared-rwx"
  shared_fs_capacity_gb   = 1
  public_address          = "localhost:8088"
}

run "a_pack_with_inputs_gets_a_secret_that_no_state_holds" {
  command = apply

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    pack_inputs          = { harbor = { license-file = "fake-licence-text" } }
    pack_inputs_revision = { harbor = 12345 }
  }

  assert {
    condition = (
      kubernetes_secret_v1.inputs[0].metadata[0].name == "harbor-inputs"
      && kubernetes_secret_v1.inputs[0].metadata[0].namespace == "harbor"
      && kubernetes_secret_v1.inputs[0].data_wo_revision == 12345
    )
    error_message = "The Secret harbor-inputs must be in the namespace of the pack, with the revision of the core."
  }

  assert {
    condition     = kubernetes_secret_v1.inputs[0].data_wo == null
    error_message = "The state must not hold the inputs."
  }
}

run "a_pack_without_inputs_gets_no_secret" {
  command = apply

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    pack_inputs          = { other = { license-key = "fake-key" } }
    pack_inputs_revision = { other = 7 }
  }

  assert {
    condition     = length(kubernetes_secret_v1.inputs) == 0
    error_message = "A pack without inputs must get no Secret <name>-inputs."
  }
}

run "a_revision_without_inputs_stops_the_plan" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    pack_inputs_revision = { harbor = 3 }
  }

  expect_failures = [kubernetes_secret_v1.inputs]
}

run "a_revision_under_one_is_refused" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    pack_inputs_revision = { harbor = 0 }
  }

  expect_failures = [var.pack_inputs_revision]
}
