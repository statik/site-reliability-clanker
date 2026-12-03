# The step before the destroy of the claim of a pack (#191): `clanker claim release` ends
# the pods that still mount the claim. The runs plan, so no destroy-time step runs; the run
# on kind in docs/HANDOFF.md shows the order of a destroy. All values are fakes.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  name                = "jupyterhub"
  workloads_namespace = false
  labels              = { clanker_env = "local", clanker_layer = "40-platform" }
  platform_namespace  = "clanker-platform"
  postgres = {
    host    = "db.example.com"
    port    = 5432
    sslmode = "disable"
    admin   = "postgres"
  }
  postgres_admin_password = "test-admin-password"
  psql_image              = "postgres@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  rwx_storage_class       = "shared-rwx"
  shared_fs_capacity_gb   = 1
}

run "the_claim_of_a_pack_has_the_step_with_the_kubeconfig_of_the_job" {
  command = plan

  module {
    source = "../../../modules/shared/platform/pack"
  }

  variables {
    claim_release = {}
  }

  assert {
    condition = (
      module.claim[0].release.namespace == "jupyterhub"
      && module.claim[0].release.claim == "jupyterhub-shared"
      && module.claim[0].release.eks == null
    )
    error_message = "The step must release the claim jupyterhub-shared in the namespace jupyterhub, with the kubeconfig of the job."
  }
}

run "on_eks_the_step_names_the_cluster" {
  command = plan

  module {
    source = "../../../modules/shared/platform/pack"
  }

  variables {
    claim_release = {
      eks = {
        cluster = "clanker-test"
        region  = "us-east-1"
        server  = "https://cluster.example.com"
        ca_data = "dGVzdC1jYQ=="
      }
    }
  }

  assert {
    condition     = module.claim[0].release.eks.cluster == "clanker-test" && module.claim[0].release.eks.server == "https://cluster.example.com"
    error_message = "On EKS the step must name the cluster and its API server."
  }
}

run "without_a_way_to_the_cluster_there_is_no_step" {
  command = plan

  module {
    source = "../../../modules/shared/platform/pack"
  }

  assert {
    condition     = length(module.claim) == 0
    error_message = "A target that gives no claim_release must get no step."
  }
}
