# The rights of the runbook and debugger identities in Kubernetes: the rights that the local
# target gives them in the namespace of each pack (internal/localtarget/identities-app.yaml).
# 20-cluster maps each role to its group with no access policy, so a group has only these
# rights. The data services are not in the cluster, so no data namespace gets a role.
locals {
  runbook_group  = "clanker-runbook"
  debugger_group = "clanker-debugger"
}

resource "kubernetes_role_v1" "runbook" {
  for_each = module.platform.packs

  metadata {
    name      = "clanker-runbook"
    namespace = each.value.namespace

    labels = {
      clanker_env   = var.env_name
      clanker_layer = local.layer
    }
  }

  # kubectl rollout status watches the deployment.
  rule {
    api_groups = ["apps"]
    resources  = ["deployments"]
    verbs      = ["get", "list", "watch", "patch"]
  }

  rule {
    api_groups = [""]
    resources  = ["pods", "pods/log"]
    verbs      = ["get", "list"]
  }

  # The data pod of the pack, which mounts its claim and runs no program of its own
  # (platform/CONTRACT.md section 4). No other pod of the namespace.
  rule {
    api_groups     = [""]
    resources      = ["pods/exec"]
    resource_names = ["${each.value.namespace}-data-0"]
    verbs          = ["create", "get"]
  }
}

resource "kubernetes_role_binding_v1" "runbook" {
  for_each = module.platform.packs

  metadata {
    name      = "clanker-runbook"
    namespace = each.value.namespace

    labels = {
      clanker_env   = var.env_name
      clanker_layer = local.layer
    }
  }

  role_ref {
    api_group = "rbac.authorization.k8s.io"
    kind      = "Role"
    name      = kubernetes_role_v1.runbook[each.key].metadata[0].name
  }

  subject {
    api_group = "rbac.authorization.k8s.io"
    kind      = "Group"
    name      = local.runbook_group
  }
}

# A debug session reads the namespace of one pack only, its targets.application of this
# layer.
resource "kubernetes_role_binding_v1" "debugger" {
  for_each = module.platform.packs

  metadata {
    name      = "clanker-debugger"
    namespace = each.value.namespace

    labels = {
      clanker_env   = var.env_name
      clanker_layer = local.layer
    }
  }

  role_ref {
    api_group = "rbac.authorization.k8s.io"
    kind      = "ClusterRole"
    name      = "view"
  }

  subject {
    api_group = "rbac.authorization.k8s.io"
    kind      = "Group"
    name      = local.debugger_group
  }
}
