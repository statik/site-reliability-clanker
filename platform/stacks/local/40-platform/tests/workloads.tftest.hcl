# The namespace for the pods that an application starts, and the namespaces that the
# collector reads. The runs use mock Kubernetes and Helm providers, so nothing is written to
# a cluster. All values are fakes.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  env_name                = "local"
  state_location          = "/test-state"
  packs                   = ["coder"]
  postgres_host           = "postgres.clanker-data.svc.cluster.local"
  postgres_port           = 5432
  postgres_sslmode        = "disable"
  postgres_admin_password = "test-admin-password"
  rwx_storage_class       = "shared-rwx"
  shared_fs_capacity_gb   = 1
  public_address          = "localhost:8088"
}

run "the_targets_name_the_workloads_namespace_of_the_pack" {
  command = apply

  # The destroy-time step of the claim runs `clanker claim release` against a cluster.
  override_module {
    target = module.platform.module.pack.module.claim
  }

  variables {
    workloads_namespaces = ["coder"]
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
    condition = output.targets == {
      coder = { application = "coder", data = "clanker-data", workloads = "coder-workloads" }
    }
    error_message = "The targets must have the namespace <name>-workloads under the key workloads."
  }
}

run "the_collector_reads_the_namespace_of_each_pack" {
  command = apply

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    packs                = ["coder", "paperboat"]
    workloads_namespaces = ["coder"]
    collector_endpoint   = "http://host.docker.internal:7070/otlp"
    collector_token      = "test-token"
  }

  assert {
    condition     = yamldecode(kubernetes_config_map_v1.collector[0].data["config.yaml"]).receivers.k8s_cluster.namespaces == ["coder", "paperboat"]
    error_message = "The collector must read the namespace of each application, and no namespace for workloads."
  }

  assert {
    condition     = output.packs["coder"].workloads_namespace == "coder-workloads" && output.packs["paperboat"].workloads_namespace == ""
    error_message = "Only the pack in workloads_namespaces gets the namespace <name>-workloads."
  }
}

run "the_workloads_namespace_admits_no_route" {
  command = apply

  module {
    source = "../../../modules/shared/platform/pack"
  }

  variables {
    name                = "coder"
    workloads_namespace = true
    labels              = { clanker_env = "local", clanker_layer = "40-platform" }
    platform_namespace  = "clanker-platform"
    postgres = {
      host    = "postgres.clanker-data.svc.cluster.local"
      port    = 5432
      sslmode = "disable"
      admin   = "postgres"
    }
    psql_image = "postgres@sha256:0000000000000000000000000000000000000000000000000000000000000000"
    collector  = { name = "clanker-collector", namespace = "clanker-observe" }
  }

  assert {
    condition = (
      kubernetes_namespace_v1.workloads[0].metadata[0].name == "coder-workloads"
      && output.workloads_namespace == "coder-workloads"
      && !contains(keys(kubernetes_namespace_v1.workloads[0].metadata[0].labels), "clanker.dev/application")
      && kubernetes_namespace_v1.app.metadata[0].labels["clanker.dev/application"] == "true"
    )
    error_message = "The namespace <name>-workloads must not have the label that the Gateway admits routes from."
  }

  assert {
    condition = (
      kubernetes_role_binding_v1.collector_view[0].metadata[0].namespace == "coder"
      && kubernetes_role_binding_v1.collector_view[0].subject[0].name == "clanker-collector"
    )
    error_message = "The collector must get the role view in the namespace of the application only."
  }
}

run "a_workloads_namespace_of_a_pack_that_is_not_there_is_refused" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    workloads_namespaces = ["paperboat"]
  }

  expect_failures = [var.workloads_namespaces]
}
