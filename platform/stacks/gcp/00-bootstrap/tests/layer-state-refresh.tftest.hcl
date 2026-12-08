# A run of 00-bootstrap after an applier wrote the state of a layer must plan no change of
# its state object. A mock provider cannot show that: the real provider plans the change. So
# these runs use the real google provider 8.11.0, which never reaches Google: it has a token
# that does not exist, the endpoint of Cloud Storage is a closed port of this machine, the
# plans do not refresh, and every other resource, module and data source has fixed values.
#
# The first run writes the state objects as if an applier then wrote each state: the MD5,
# CRC32C and generation of the object in the bucket are not those of the content that
# 00-bootstrap wrote. A refresh reads them so. The second run plans with the real provider.

provider "google" {
  project                 = "test-project"
  region                  = "us-central1"
  access_token            = "not-a-token"
  storage_custom_endpoint = "http://127.0.0.1:9/storage/v1/"
}

variables {
  env_name         = "test"
  state_location   = "test-state"
  broker_principal = "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
  ttl_hours        = 72
  project_id       = "test-project"
  region           = "us-central1"
}

override_data {
  target = data.google_storage_buckets.state
  values = { buckets = [] }
}

override_resource { target = google_project_service.required }
override_resource { target = google_secret_manager_secret.postgres_admin }

override_module {
  target  = module.state_bucket
  outputs = { name = "test-state", lifecycle_rule = [], force_destroy = true }
}

override_module {
  target  = module.evidence_bucket
  outputs = { name = "test-project-test-evidence", lifecycle_rule = [], force_destroy = true }
}

override_module {
  target  = module.backup_bucket
  outputs = { name = "test-project-test-backup", lifecycle_rule = [], force_destroy = true }
}

override_module {
  target = module.agent_identities
  outputs = {
    layers               = ["10-network", "20-cluster", "30-data", "40-platform", "50-app"]
    identities           = {}
    permission_guard     = ""
    deny_guard           = true
    node_service_account = "clanker-test-node@test-project.iam.gserviceaccount.com"
  }
}

run "an_applier_writes_each_state_after_the_first_apply" {
  command = apply

  override_resource {
    target = google_storage_bucket_object.layer_state
    values = {
      md5hash    = "c3RhdGUgb2YgYW4gYXBwbGllcg=="
      crc32c     = "YXBwbGllcg=="
      generation = 1796700648213640
    }
  }

  assert {
    condition     = length(google_storage_bucket_object.layer_state) == 5
    error_message = "00-bootstrap must write a state object for each layer from 10 to 50."
  }
}

run "a_later_run_plans_no_change_of_a_state_that_an_applier_wrote" {
  command = plan

  plan_options {
    refresh = false
  }

  assert {
    condition = alltrue([
      for object in google_storage_bucket_object.layer_state :
      object.md5hash == "c3RhdGUgb2YgYW4gYXBwbGllcg==" &&
      object.crc32c == "YXBwbGllcg==" && object.generation == 1796700648213640
    ])
    error_message = "The plan must keep the object that the applier wrote: ignore_changes = all."
  }
}
