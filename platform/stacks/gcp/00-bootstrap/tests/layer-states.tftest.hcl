# The empty state of each layer above 00-bootstrap: the object, its content, and the states
# that the layer does not write. The google provider is a mock and the random provider is
# real, so the runs call no API. All names and IDs are fakes. layer-state-refresh.tftest.hcl
# plans the object with the real google provider after an applier wrote the state.

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "mock-account@test-project.iam.gserviceaccount.com"
      member = "serviceAccount:mock-account@test-project.iam.gserviceaccount.com"
      name   = "projects/test-project/serviceAccounts/mock-account@test-project.iam.gserviceaccount.com"
    }
  }

  mock_resource "google_secret_manager_secret" {
    defaults = { id = "projects/test-project/secrets/clanker-test-postgres-admin" }
  }

  # Before the first apply the state bucket does not exist: the list of the buckets of the
  # project does not hold it.
  mock_data "google_storage_buckets" {
    defaults = { buckets = [] }
  }
}

variables {
  env_name         = "test"
  state_location   = "test-state"
  broker_principal = "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
  ttl_hours        = 72
  project_id       = "test-project"
  region           = "us-central1"

  layers = ["10-network", "20-cluster", "30-data", "40-platform", "50-app"]
  states = {
    "10-network"  = "test/10-network/default.tfstate"
    "20-cluster"  = "test/20-cluster/default.tfstate"
    "30-data"     = "test/30-data/default.tfstate"
    "40-platform" = "test/40-platform/default.tfstate"
    "50-app"      = "test/50-app/default.tfstate"
  }
}

run "a_new_environment_gets_one_state_object_per_layer_in_the_state_bucket" {
  command = plan

  assert {
    condition     = keys(google_storage_bucket_object.layer_state) == var.layers
    error_message = "00-bootstrap must write a state object for each layer from 10 to 50."
  }

  assert {
    condition     = toset(module.agent_identities.layers) == toset(var.layers)
    error_message = "The layers of the state objects must be the layers with an applier."
  }

  assert {
    condition = alltrue([
      for layer, object in google_storage_bucket_object.layer_state :
      object.name == var.states[layer] && object.bucket == "test-state"
    ])
    error_message = "The state of a layer must be <env>/<layer>/default.tfstate in the bucket."
  }

  assert {
    condition = alltrue([
      for object in google_storage_bucket_object.layer_state :
      object.deletion_policy == "ABANDON"
    ])
    error_message = "A destroy of 00-bootstrap must not delete the state of a layer."
  }

  assert {
    condition     = length(data.google_storage_bucket_objects.layer_states) == 0
    error_message = "Without the state bucket the layer must not list its objects."
  }
}

run "a_bucket_whose_name_only_starts_with_the_state_bucket_is_not_the_state_bucket" {
  command = plan

  override_data {
    target = data.google_storage_buckets.state
    values = {
      buckets = [{
        name          = "test-state-old"
        labels        = {}
        location      = "US-CENTRAL1"
        self_link     = ""
        storage_class = "STANDARD"
      }]
    }
  }

  assert {
    condition     = length(data.google_storage_bucket_objects.layer_states) == 0
    error_message = "Only the bucket of state_location is the state bucket."
  }
}

# The bucket holds the state of 10-network, which a person or an applier wrote before
# 00-bootstrap had this code, and objects that are not states of this environment.
run "a_state_that_exists_before_the_first_apply_is_left_to_its_owner" {
  command = plan

  override_data {
    target = data.google_storage_buckets.state
    values = {
      buckets = [{
        name          = "test-state"
        labels        = {}
        location      = "US-CENTRAL1"
        self_link     = ""
        storage_class = "STANDARD"
      }]
    }
  }

  override_data {
    target = data.google_storage_bucket_objects.layer_states
    values = {
      bucket_objects = [
        {
          name          = "test/10-network/default.tfstate"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
        {
          name          = "test/20-cluster/default.tflock"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
        {
          name          = "test-x/30-data/default.tfstate"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
      ]
    }
  }

  assert {
    condition = keys(google_storage_bucket_object.layer_state) == [
      "20-cluster", "30-data", "40-platform", "50-app",
    ]
    error_message = "00-bootstrap must write no object over a state that exists."
  }

  assert {
    condition = (
      terraform_data.layer_state_found["10-network"].input &&
      !terraform_data.layer_state_found["20-cluster"].input &&
      !terraform_data.layer_state_found["30-data"].input
    )
    error_message = "Only an object <env>/<layer>/default.tfstate is the state of a layer."
  }
}

run "the_first_apply_writes_an_empty_state_of_format_version_4" {
  command = apply

  assert {
    condition = alltrue([
      for layer, object in google_storage_bucket_object.layer_state :
      jsondecode(object.content) == {
        version           = 4
        terraform_version = "1.10.0"
        serial            = 0
        lineage           = random_uuid.layer_state_lineage[layer].result
        outputs           = {}
        resources         = []
      }
    ])
    error_message = "Each object must be an empty state: version 4, serial 0, no resource."
  }

  assert {
    condition = length(distinct([
      for object in google_storage_bucket_object.layer_state : jsondecode(object.content).lineage
    ])) == 5
    error_message = "Each state must have a lineage of its own."
  }

  assert {
    condition = alltrue([
      for uuid in random_uuid.layer_state_lineage :
      can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", uuid.result))
    ])
    error_message = "The lineage of a state must be a UUID."
  }
}

# At each later run the bucket holds the states that 00-bootstrap wrote, and that an applier
# wrote after it.
run "a_later_run_keeps_each_state_object_that_the_layer_wrote" {
  command = apply

  override_data {
    target = data.google_storage_buckets.state
    values = {
      buckets = [{
        name          = "test-state"
        labels        = {}
        location      = "US-CENTRAL1"
        self_link     = ""
        storage_class = "STANDARD"
      }]
    }
  }

  override_data {
    target = data.google_storage_bucket_objects.layer_states
    values = {
      bucket_objects = [
        {
          name          = "test/10-network/default.tfstate"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
        {
          name          = "test/20-cluster/default.tfstate"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
        {
          name          = "test/30-data/default.tfstate"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
        {
          name          = "test/40-platform/default.tfstate"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
        {
          name          = "test/50-app/default.tfstate"
          content_type  = ""
          media_link    = ""
          self_link     = ""
          storage_class = "STANDARD"
          updated       = ""
        },
      ]
    }
  }

  assert {
    condition     = keys(google_storage_bucket_object.layer_state) == var.layers
    error_message = "00-bootstrap must keep the state object of each layer that it wrote."
  }

  assert {
    condition = alltrue([
      for layer, object in google_storage_bucket_object.layer_state :
      jsondecode(object.content).lineage == random_uuid.layer_state_lineage[layer].result
    ])
    error_message = "A later run must keep each state object and its lineage."
  }
}

# A new lineage changes the content in the configuration. The object keeps the content of
# the first apply: after it, the applier of the layer owns the content.
run "the_object_never_takes_a_new_content_from_the_configuration" {
  command = apply

  plan_options {
    replace = [random_uuid.layer_state_lineage["30-data"]]
  }

  assert {
    condition = (
      jsondecode(google_storage_bucket_object.layer_state["30-data"].content).lineage !=
      random_uuid.layer_state_lineage["30-data"].result
    )
    error_message = "The state object must keep the content of its first apply."
  }

  assert {
    condition = (
      jsondecode(google_storage_bucket_object.layer_state["10-network"].content).lineage ==
      random_uuid.layer_state_lineage["10-network"].result
    )
    error_message = "The other state objects must not change."
  }
}
