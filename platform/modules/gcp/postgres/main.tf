locals {
  major_version = split(".", var.postgres_version)[0]
}

# Cloud SQL does not release an instance name for about a week after deletion.
resource "random_id" "instance_suffix" {
  byte_length = 3
}

resource "random_password" "admin" {
  length  = 32
  special = false
}

# Cloud SQL sets the password of the user postgres when it creates the instance (rootPassword),
# so the applier needs no right on Cloud SQL users: IAM Conditions cannot limit those rights
# to the instances of this environment.
resource "google_sql_database_instance" "this" {
  name             = "${var.name}-${random_id.instance_suffix.hex}"
  region           = var.region
  database_version = "POSTGRES_${local.major_version}"
  root_password    = random_password.admin.result

  deletion_protection = var.deletion_protection

  settings {
    tier              = "db-f1-micro"
    edition           = "ENTERPRISE"
    availability_type = "ZONAL"
    disk_type         = "PD_SSD"
    disk_size         = var.storage_gb
    disk_autoresize   = false
    user_labels       = var.labels

    ip_configuration {
      ipv4_enabled    = false
      private_network = var.network_id
    }

    backup_configuration {
      enabled    = true
      start_time = "03:00"

      backup_retention_settings {
        retained_backups = var.backup_retention_days
        retention_unit   = "COUNT"
      }
    }
  }
}

# 00-bootstrap makes the secret. The applier of this layer can add a version to that secret
# only.
resource "google_secret_manager_secret_version" "admin_password" {
  secret      = var.admin_secret
  secret_data = random_password.admin.result

  # The version must not exist before the database accepts the password.
  depends_on = [google_sql_database_instance.this]
}
