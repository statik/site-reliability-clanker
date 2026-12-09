# The objects of each pack in modules/shared/platform and its module pack, and the targets
# of the local root. The runs apply with mock Kubernetes and Helm providers, so no Job runs.
# All values are fakes.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  env_name       = "local"
  state_location = "/test-state"
  packs          = ["paperboat"]
}

run "the_local_root_names_everything_after_the_pack" {
  command = apply

  # The destroy-time step of the claim runs `clanker claim release` against a cluster.
  override_module {
    target = module.platform.module.pack.module.claim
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
    condition = output.packs == {
      paperboat = {
        namespace           = "paperboat"
        workloads_namespace = ""
        secret_name         = "paperboat-db"
        shared_volume_claim = "paperboat-shared"
      }
    }
    error_message = "The namespace, the Secret and the claim must have the name of the pack."
  }

  assert {
    condition = output.targets == {
      paperboat = { application = "paperboat", data = "clanker-data", workloads = "" }
    }
    error_message = "The targets must be the namespace of the pack and clanker-data, and no namespace for workloads."
  }
}

run "each_pack_gets_its_own_objects" {
  command = apply

  # The destroy-time step of the claim runs `clanker claim release` against a cluster.
  override_module {
    target = module.platform.module.pack.module.claim
  }

  variables {
    packs                = ["paperboat", "nginx"]
    workloads_namespaces = ["nginx"]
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
    condition = (
      output.packs["nginx"].secret_name == "nginx-db"
      && output.packs["nginx"].shared_volume_claim == "nginx-shared"
      && output.packs["paperboat"].secret_name == "paperboat-db"
    )
    error_message = "Each pack must get its own Secret and claim."
  }

  assert {
    condition = output.targets == {
      paperboat = { application = "paperboat", data = "clanker-data", workloads = "" }
      nginx     = { application = "nginx", data = "clanker-data", workloads = "nginx-workloads" }
    }
    error_message = "The targets must have the namespaces of each pack under its name."
  }
}

run "the_application_gets_its_own_role_and_never_the_administrator" {
  command = apply

  module {
    source = "../../../modules/shared/platform/pack"
  }

  variables {
    name                = "harbor"
    workloads_namespace = false
    labels              = { clanker_env = "local", clanker_layer = "40-platform" }
    platform_namespace  = "clanker-platform"
    postgres = {
      host    = "db.example.com"
      port    = 5432
      sslmode = "require"
      admin   = "postgres"
    }
    postgres_admin_password = "test-admin-password"
    psql_image              = "postgres@sha256:0000000000000000000000000000000000000000000000000000000000000000"
    rwx_storage_class       = "shared-rwx"
    shared_fs_capacity_gb   = 1
  }

  assert {
    condition = (
      kubernetes_secret_v1.database.metadata[0].name == "harbor-db"
      && kubernetes_secret_v1.database.metadata[0].namespace == "harbor"
      && toset(keys(kubernetes_secret_v1.database.data)) == toset([
        "PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGSSLMODE", "DATABASE_URL",
      ])
    )
    error_message = "The Secret <name>-db in the namespace of the pack must have the libpq keys and DATABASE_URL."
  }

  assert {
    condition = (
      kubernetes_secret_v1.database.data["PGUSER"] == "harbor"
      && kubernetes_secret_v1.database.data["PGDATABASE"] == "harbor"
      && kubernetes_secret_v1.database.data["PGSSLMODE"] == "require"
      && kubernetes_secret_v1.database.data["DATABASE_URL"] == format(
        "postgresql://harbor:%s@db.example.com:5432/harbor?sslmode=require",
        random_password.database.result,
      )
    )
    error_message = "The application must connect as the role of the pack to its database, with the sslmode of the target."
  }

  assert {
    condition = alltrue([
      for value in values(kubernetes_secret_v1.database.data) :
      !strcontains(value, "test-admin-password") && !strcontains(value, "postgres:")
    ])
    error_message = "The Secret of the application must not hold the administrator credential."
  }

  assert {
    condition = (
      kubernetes_job_v1.database.metadata[0].namespace == "clanker-platform"
      && can(regex("^harbor-database-[0-9a-f]{10}$", kubernetes_job_v1.database.metadata[0].name))
      && kubernetes_secret_v1.database_job.metadata[0].namespace == "clanker-platform"
      && kubernetes_secret_v1.database_job.data["PGUSER"] == "postgres"
      && kubernetes_secret_v1.database_job.data["PGPASSWORD"] == "test-admin-password"
      && kubernetes_secret_v1.database_job.data["APP_ROLE"] == "harbor"
      && kubernetes_secret_v1.database_job.data["APP_PASSWORD"] == random_password.database.result
    )
    error_message = "The Job and the administrator credential must be in the namespace of the platform."
  }

  assert {
    condition = (
      helm_release.database.name == "harbor-database"
      && helm_release.database.namespace == "clanker-platform"
      && endswith(helm_release.database.chart, "/drop")
      && yamldecode(helm_release.database.values[0]).secret == "harbor-database"
      && strcontains(yamldecode(helm_release.database.values[0]).sql, "DROP DATABASE IF EXISTS %I WITH (FORCE)")
    )
    error_message = "The release <name>-database must hold the hook that drops the database with the credential of the Job."
  }

  assert {
    condition     = length(kubernetes_role_binding_v1.collector_view) == 0
    error_message = "With no collector the namespace gets no binding of the collector."
  }
}

run "an_sslmode_that_drivers_refuse_is_refused" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    postgres_host           = "db.example.com"
    postgres_port           = 5432
    postgres_sslmode        = "prefer"
    postgres_admin_password = "test-admin-password"
    rwx_storage_class       = "shared-rwx"
    shared_fs_capacity_gb   = 1
  }

  expect_failures = [var.postgres_sslmode]
}

run "a_name_that_is_not_a_pack_name_is_refused" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    packs                   = ["paperboat", "Paper_Boat"]
    postgres_host           = "db.example.com"
    postgres_port           = 5432
    postgres_sslmode        = "disable"
    postgres_admin_password = "test-admin-password"
    rwx_storage_class       = "shared-rwx"
    shared_fs_capacity_gb   = 1
  }

  expect_failures = [var.packs]
}

run "a_pack_twice_is_refused" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    packs                   = ["paperboat", "paperboat"]
    postgres_host           = "db.example.com"
    postgres_port           = 5432
    postgres_sslmode        = "disable"
    postgres_admin_password = "test-admin-password"
    rwx_storage_class       = "shared-rwx"
    shared_fs_capacity_gb   = 1
  }

  expect_failures = [var.packs]
}

run "an_environment_without_a_pack_is_refused" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    packs                   = []
    postgres_host           = "db.example.com"
    postgres_port           = 5432
    postgres_sslmode        = "disable"
    postgres_admin_password = "test-admin-password"
    rwx_storage_class       = "shared-rwx"
    shared_fs_capacity_gb   = 1
  }

  expect_failures = [var.packs]
}
