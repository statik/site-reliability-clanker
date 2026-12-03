# The database of the application and its own role, which is not a superuser. Only the
# cluster reaches Postgres on every target, so a Job in the cluster makes them with psql, as
# the administrator. The Job and the administrator credential are in the namespace of the
# platform. The application namespace gets only the Secret of the role.
locals {
  database_job_name = "${var.name}-database"
  database_sql      = file("${path.module}/database.sql")

  database_url = format(
    "postgresql://%s:%s@%s:%d/%s?sslmode=%s",
    var.name, random_password.database.result, var.postgres.host, var.postgres.port,
    var.name, var.postgres.sslmode,
  )

  # The name of the Job ends with a hash of these inputs, so that a change of one of them
  # replaces the Job, and the new Job runs. OpenTofu would update the Job in place for a
  # change of its template, and a Job that exists does not run again. The administrator
  # password is not an input: when it rotates, the role and the database are still there.
  database_job_inputs = nonsensitive(sha256(jsonencode({
    sql      = local.database_sql
    image    = var.psql_image
    host     = var.postgres.host
    port     = var.postgres.port
    sslmode  = var.postgres.sslmode
    role     = var.name
    password = random_password.database.result
  })))
}

# No special characters, so that the password needs no escaping in DATABASE_URL.
resource "random_password" "database" {
  length  = 32
  special = false
}

resource "kubernetes_secret_v1" "database_job" {
  metadata {
    name      = local.database_job_name
    namespace = var.platform_namespace
    labels    = var.labels
  }

  data = {
    PGHOST       = var.postgres.host
    PGPORT       = tostring(var.postgres.port)
    PGDATABASE   = "postgres"
    PGUSER       = var.postgres.admin
    PGPASSWORD   = var.postgres_admin_password
    PGSSLMODE    = var.postgres.sslmode
    APP_ROLE     = var.name
    APP_PASSWORD = random_password.database.result
  }
}

resource "kubernetes_config_map_v1" "database_job" {
  metadata {
    name      = local.database_job_name
    namespace = var.platform_namespace
    labels    = var.labels
  }

  data = {
    "database.sql" = local.database_sql
  }
}

resource "kubernetes_job_v1" "database" {
  metadata {
    name      = "${local.database_job_name}-${substr(local.database_job_inputs, 0, 10)}"
    namespace = var.platform_namespace
    labels    = var.labels
  }

  spec {
    backoff_limit = 4

    template {
      metadata {
        labels = { app = local.database_job_name }
      }

      spec {
        restart_policy = "Never"

        container {
          name    = "psql"
          image   = var.psql_image
          command = ["psql", "--no-psqlrc", "--file=/sql/database.sql"]

          env_from {
            secret_ref {
              name = kubernetes_secret_v1.database_job.metadata[0].name
            }
          }

          resources {
            requests = { cpu = "10m", memory = "32Mi" }
            limits   = { memory = "128Mi" }
          }

          # User postgres of the image.
          security_context {
            run_as_non_root            = true
            run_as_user                = 70
            allow_privilege_escalation = false
            read_only_root_filesystem  = true
            capabilities {
              drop = ["ALL"]
            }
          }

          volume_mount {
            name       = "sql"
            mount_path = "/sql"
            read_only  = true
          }
        }

        volume {
          name = "sql"
          config_map {
            name = kubernetes_config_map_v1.database_job.metadata[0].name
          }
        }
      }
    }
  }

  wait_for_completion = true

  timeouts {
    create = "5m"
    update = "5m"
  }
}

resource "kubernetes_secret_v1" "database" {
  metadata {
    name      = "${var.name}-db"
    namespace = kubernetes_namespace_v1.app.metadata[0].name
    labels    = var.labels
  }

  data = {
    PGHOST       = var.postgres.host
    PGPORT       = tostring(var.postgres.port)
    PGDATABASE   = var.name
    PGUSER       = var.name
    PGPASSWORD   = random_password.database.result
    PGSSLMODE    = var.postgres.sslmode
    DATABASE_URL = local.database_url
  }

  # The role exists before the application can read its credential.
  depends_on = [kubernetes_job_v1.database]
}

# The removal of the pack drops its database and its role. The release holds no object: its
# chart has only a pre-delete hook, a Job that runs drop.sql with psql as the administrator.
# Helm waits for the hook, and a hook that fails stops the destroy, so the role and the
# database are never gone while the rest of the pack stays. The release depends on the
# credential of the Job, so OpenTofu destroys it first.
resource "helm_release" "database" {
  name      = local.database_job_name
  namespace = var.platform_namespace
  chart     = "${path.module}/drop"

  values = [yamlencode({
    image  = var.psql_image
    secret = kubernetes_secret_v1.database_job.metadata[0].name
    sql    = file("${path.module}/drop.sql")
  })]

  depends_on = [kubernetes_job_v1.database]
}
