# The node pool of 20-cluster runs Arm nodes (#386), because every release image is arm64.
# All names and IDs are fakes.

mock_provider "google" {
  mock_resource "google_container_cluster" {
    defaults = {
      master_version = "1.36.4-gke.1469000"
      master_auth    = { cluster_ca_certificate = "dGVzdC1jYQ==" }
    }
  }
}

variables {
  name                 = "test"
  project_id           = "test-project"
  region               = "us-central1"
  zones                = ["us-central1-a"]
  network_id           = "projects/test-project/global/networks/test-network"
  subnet_id            = "projects/test-project/regions/us-central1/subnetworks/test-subnet"
  pods_range_name      = "pods"
  services_range_name  = "services"
  kubernetes_version   = "1.36"
  node_image_version   = ""
  node_count           = 2
  node_size            = "c4a-standard-2"
  node_service_account = "clanker-test-node@test-project.iam.gserviceaccount.com"
  labels               = { clanker_env = "test", clanker_layer = "20-cluster", clanker_ttl = "72h" }
  deletion_protection  = false
}

run "c4a_nodes_boot_from_hyperdisk_without_the_arm_taint" {
  command = plan

  module {
    source = "../../../modules/gcp/kubernetes"
  }

  assert {
    condition = (
      google_container_node_pool.default.node_config[0].machine_type == "c4a-standard-2" &&
      google_container_node_pool.default.node_config[0].disk_type == "hyperdisk-balanced"
    )
    error_message = "A C4A node must boot from Hyperdisk Balanced: C4A has no Persistent Disk."
  }

  # Every node is Arm and the charts of the packs set no toleration for the taint
  # kubernetes.io/arch=arm64:NoSchedule, so the nodes must not get it.
  assert {
    condition     = google_container_node_pool.default.node_config[0].taint_config[0].architecture_taint_behavior == "NONE"
    error_message = "The Arm nodes must not get the architecture taint."
  }

  assert {
    condition     = google_container_cluster.this.enable_l4_ilb_subsetting == true
    error_message = "The cluster needs GKE subsetting for the reserved address of the internal load balancer."
  }
}

run "t2a_nodes_boot_from_persistent_disk" {
  command = plan

  module {
    source = "../../../modules/gcp/kubernetes"
  }

  variables {
    node_size = "t2a-standard-2"
  }

  assert {
    condition     = google_container_node_pool.default.node_config[0].disk_type == "pd-balanced"
    error_message = "A T2A node boots from Persistent Disk Balanced."
  }
}

run "an_x86_machine_type_is_refused" {
  command = plan

  module {
    source = "../../../modules/gcp/kubernetes"
  }

  variables {
    node_size = "e2-standard-2"
  }

  expect_failures = [var.node_size]
}
