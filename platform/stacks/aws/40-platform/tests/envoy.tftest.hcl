# The Envoy pods behind the NLB of 40-platform, from the shared platform module that this
# layer calls. The NLB has one node in each zone, and each node answers only through a ready
# Envoy pod in its zone unless cross-zone load balancing is on. The gateway chart copies
# envoyService, envoyDeployment and envoyPDB into the EnvoyProxy as they are, so the values
# are what Envoy Gateway gets. tests/load_balancer.tftest.hcl checks the annotations of this
# layer. All values are fakes.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  env_name                = "test-env"
  app_name                = "paperboat"
  postgres_host           = "db.example.com"
  postgres_port           = 5432
  postgres_sslmode        = "require"
  postgres_admin_password = "test-password"
  rwx_storage_class       = "efs-rwx"
  shared_fs_capacity_gb   = 5
}

run "envoy_runs_two_pods_in_two_zones_behind_the_nlb" {
  command = plan

  module {
    source = "../../../modules/shared/platform"
  }

  variables {
    service_annotations = {
      "service.beta.kubernetes.io/aws-load-balancer-type"                              = "nlb"
      "service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled" = "true"
    }
  }

  assert {
    condition = yamldecode(helm_release.gateway.values[0]).envoyService == {
      name                  = "clanker-envoy"
      type                  = "LoadBalancer"
      nodePort              = 0
      externalTrafficPolicy = "Local"
      annotations = {
        "service.beta.kubernetes.io/aws-load-balancer-type"                              = "nlb"
        "service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled" = "true"
      }
    }
    error_message = "The Envoy Service must keep the policy Local and the annotations of the root."
  }

  assert {
    condition     = yamldecode(helm_release.gateway.values[0]).envoyDeployment.replicas == 2
    error_message = "Envoy must run two pods, so that a node or a zone loss leaves one."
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
    error_message = "The Envoy pods of the Gateway must spread over the zones."
  }

  assert {
    condition     = yamldecode(helm_release.gateway.values[0]).envoyPDB == { minAvailable = 1 }
    error_message = "A PodDisruptionBudget must keep one Envoy pod during a node drain."
  }
}
