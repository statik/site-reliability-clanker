# The Envoy pods and the NodePort Service of the gateway on the local target. The runs use
# mock Kubernetes and Helm providers, so nothing is written to a cluster. All values are
# fakes. The gateway chart copies envoyDeployment and envoyPDB into the EnvoyProxy as they
# are, and each field of envoyService into its envoyService.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  env_name                = "local"
  app_name                = "paperboat"
  postgres_host           = "postgres.clanker-data.svc.cluster.local"
  postgres_port           = 5432
  postgres_sslmode        = "disable"
  postgres_admin_password = "test-admin-password"
  rwx_storage_class       = "shared-rwx"
  shared_fs_capacity_gb   = 1
  public_address          = "localhost:8088"
}

# The nodes of kind have no zone label. With ScheduleAnyway both pods still run on one node.
run "envoy_runs_two_pods_behind_the_node_port" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    node_port   = 30080
    public_port = 8088
  }

  assert {
    condition = yamldecode(helm_release.gateway.values[0]).envoyService == {
      name                  = "clanker-envoy"
      type                  = "NodePort"
      nodePort              = 30080
      externalTrafficPolicy = "Cluster"
      annotations           = {}
    }
    error_message = "The local Service of Envoy must be a NodePort Service with the policy Cluster."
  }

  assert {
    condition     = yamldecode(helm_release.gateway.values[0]).envoyDeployment.replicas == 2
    error_message = "Envoy must run two pods on every target."
  }

  assert {
    condition = yamldecode(helm_release.gateway.values[0]).envoyDeployment.pod == {
      topologySpreadConstraints = [{
        maxSkew           = 1
        topologyKey       = "topology.kubernetes.io/zone"
        whenUnsatisfiable = "ScheduleAnyway"
        labelSelector = {
          matchLabels = {
            "gateway.envoyproxy.io/owning-gateway-name"      = "clanker"
            "gateway.envoyproxy.io/owning-gateway-namespace" = "clanker-gateway"
          }
        }
        matchLabelKeys = ["pod-template-hash"]
      }]
    }
    error_message = "The spread over the zones must be a preference: kind must run both pods."
  }

  assert {
    condition     = yamldecode(helm_release.gateway.values[0]).envoyPDB == { minAvailable = 1 }
    error_message = "A PodDisruptionBudget must keep one Envoy pod during a node drain."
  }
}
