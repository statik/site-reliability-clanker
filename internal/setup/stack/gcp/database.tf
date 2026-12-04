# The database of the core. It holds all state of the control plane, so the core keeps
# nothing on its disk.
#
# The instance has no IP address of its own: no public one (the organization forbids it) and
# no private one by private services access, which needs a peering and an allocated range in
# the network of the person. The core reaches it through a Private Service Connect endpoint,
# an internal address and a forwarding rule in the subnet.

locals {
  database_port = 5432
  database_name = "clanker"
  database_user = "clanker"

  # The core gives up a statement after this time, as on AWS: the check of the audit chain
  # reads every event in one statement, and the change of the schema at the start has 30
  # seconds. A statement that runs for 5 minutes is stuck and holds the one connection.
  database_statement_timeout = "5min"
}

# Letters and digits only: the password goes into a URL.
resource "random_password" "database" {
  length  = 40
  special = false
}

resource "google_sql_database_instance" "core" {
  name             = local.name
  database_version = "POSTGRES_18"
  region           = var.region

  # OpenTofu refuses to delete the instance while this is true; Cloud SQL refuses while
  # deletion_protection_enabled is true. The removal turns both off in its own plan.
  deletion_protection = var.database_deletion_protection

  settings {
    # Cloud SQL makes a PostgreSQL 16 or later instance of the edition ENTERPRISE_PLUS when
    # none is named, which has no small machine types.
    edition                     = "ENTERPRISE"
    tier                        = var.database_tier
    availability_type           = "ZONAL"
    disk_type                   = "PD_SSD"
    disk_size                   = 10
    disk_autoresize             = true
    disk_autoresize_limit       = 100
    deletion_protection_enabled = var.database_deletion_protection
    # The provider gives Cloud SQL no default labels.
    user_labels = local.labels

    ip_configuration {
      ipv4_enabled = false
      ssl_mode     = "ENCRYPTED_ONLY"

      psc_config {
        psc_enabled               = true
        allowed_consumer_projects = [var.project_id]
      }
    }

    # A backup of each day, and the log of each change for 7 days, so the database can go
    # back to any second of them (point-in-time recovery).
    backup_configuration {
      enabled                        = true
      point_in_time_recovery_enabled = true
      transaction_log_retention_days = 7

      backup_retention_settings {
        retained_backups = var.database_backup_days
        retention_unit   = "COUNT"
      }
    }

    # Cloud SQL takes this backup when it deletes the instance, and keeps it after the
    # deletion. The proof of the removal leaves it out.
    final_backup_config {
      enabled        = var.database_final_backup
      retention_days = 30
    }

    # The same values as the parameter group on AWS (#293): PostgreSQL ends the session of
    # a core that stopped without closing it within about a minute, and with it the writer
    # lock; a session idle in a transaction for a minute ends; a wait for a lock longer than
    # one second is logged with the process that holds it.
    database_flags {
      name  = "tcp_keepalives_idle"
      value = "30"
    }

    database_flags {
      name  = "tcp_keepalives_interval"
      value = "10"
    }

    database_flags {
      name  = "tcp_keepalives_count"
      value = "3"
    }

    database_flags {
      name  = "idle_in_transaction_session_timeout"
      value = "60000"
    }

    database_flags {
      name  = "log_lock_waits"
      value = "on"
    }
  }

  depends_on = [google_project_service.home]
}

# The core owns the tables in the database, so Cloud SQL could not drop the user or the
# database before the instance. The destroy leaves both to the deletion of the instance.
resource "google_sql_database" "core" {
  name            = local.database_name
  instance        = google_sql_database_instance.core.name
  deletion_policy = "ABANDON"
}

resource "google_sql_user" "core" {
  name            = local.database_user
  instance        = google_sql_database_instance.core.name
  password        = random_password.database.result
  deletion_policy = "ABANDON"
}

# The endpoint of the database in the subnet. Cloud SQL accepts it, because the instance
# allows this project.
resource "google_compute_address" "database" {
  name         = "${local.name}-db"
  region       = var.region
  subnetwork   = data.google_compute_subnetwork.this.self_link
  address_type = "INTERNAL"

  depends_on = [google_project_service.home]
}

resource "google_compute_forwarding_rule" "database" {
  name                  = "${local.name}-db"
  region                = var.region
  network               = var.network
  ip_address            = google_compute_address.database.id
  target                = google_sql_database_instance.core.psc_service_attachment_link
  load_balancing_scheme = ""
}

locals {
  # The instance requires TLS (ssl_mode). The option sets the statement timeout on each
  # connection of the core, as libpq and pgx both read it.
  database_url = format("postgres://%s:%s@%s:%d/%s?sslmode=require&%s", local.database_user,
    random_password.database.result, google_compute_address.database.address,
    local.database_port, local.database_name,
  "options=-c%20statement_timeout%3D${local.database_statement_timeout}")
}
