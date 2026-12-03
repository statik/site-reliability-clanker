# The database of 30-data (#385): the applier of 30-data has no right on Cloud SQL users, so
# Cloud SQL sets the password of postgres when it creates the instance, and the password goes
# into the secret that 00-bootstrap made. All names and IDs are fakes.

mock_provider "google" {}
mock_provider "random" {}

variables {
  name                  = "clanker-test-30-postgres"
  region                = "us-central1"
  network_id            = "projects/test-project/global/networks/test-network"
  admin_secret          = "projects/test-project/secrets/clanker-test-postgres-admin"
  postgres_version      = "17.5"
  storage_gb            = 10
  backup_retention_days = 7
  labels                = { clanker_env = "test", clanker_layer = "30-data", clanker_ttl = "72h" }
  deletion_protection   = false
}

run "the_password_is_set_on_create_and_written_into_the_secret_of_00_bootstrap" {
  command = plan

  module {
    source = "../../../modules/gcp/postgres"
  }

  assert {
    condition     = google_sql_database_instance.this.root_password == random_password.admin.result
    error_message = "Cloud SQL must set the password of postgres on create: the applier has no right on Cloud SQL users."
  }

  assert {
    condition = (
      google_secret_manager_secret_version.admin_password.secret == "projects/test-project/secrets/clanker-test-postgres-admin" &&
      google_secret_manager_secret_version.admin_password.secret_data == random_password.admin.result
    )
    error_message = "The password must go into the secret that 00-bootstrap made."
  }

  assert {
    condition     = startswith(google_sql_database_instance.this.name, "clanker-test-30-postgres-")
    error_message = "The instance name must be the name prefix and a random suffix."
  }
}
