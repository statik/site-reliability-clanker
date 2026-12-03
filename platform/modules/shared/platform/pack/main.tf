terraform {
  required_version = ">= 1.11"

  required_providers {
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "3.5.0"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "3.3.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}

# The objects of the platform for one application pack: its namespaces, its shared claim,
# its database role and database, and the binding of the collector. Each pack of the
# environment has one instance of this module, so the objects of two packs never mix.
locals {
  application_label   = { "clanker.dev/application" = "true" }
  workloads_namespace = "${var.name}-workloads"
  kept_labels         = var.drift.namespace_labels
  kept_annotations    = var.drift.namespace_annotations
}

# The rules of drift can keep labels and annotations of each namespace (modules/shared/drift).
resource "kubernetes_namespace_v1" "app" {
  metadata {
    name = var.name
    labels = merge(
      var.labels, local.application_label, lookup(local.kept_labels, var.name, {}),
    )
    annotations = lookup(local.kept_annotations, var.name, null)
  }
}

# The pods that the application starts. They can have any spec, so they are not in the
# namespace of the application, where a pod could mount the Secret <name>-db. The namespace
# has no label of the application: the Gateway admits no route from it.
resource "kubernetes_namespace_v1" "workloads" {
  count = var.workloads_namespace ? 1 : 0

  metadata {
    name        = local.workloads_namespace
    labels      = merge(var.labels, lookup(local.kept_labels, local.workloads_namespace, {}))
    annotations = lookup(local.kept_annotations, local.workloads_namespace, null)
  }
}

resource "kubernetes_persistent_volume_claim_v1" "shared" {
  metadata {
    name      = "${var.name}-shared"
    namespace = kubernetes_namespace_v1.app.metadata[0].name
    labels    = var.labels
  }

  spec {
    access_modes       = ["ReadWriteMany"]
    storage_class_name = var.rwx_storage_class

    resources {
      requests = { storage = "${var.shared_fs_capacity_gb}Gi" }
    }
  }
}

# Before the claim goes, the pods that the application started and that still mount it
# end (claim/main.tf). The module gets the name of the claim from the claim, so OpenTofu
# destroys it first.
module "claim" {
  source = "./claim"
  count  = var.claim_release == null ? 0 : 1

  namespace = kubernetes_namespace_v1.app.metadata[0].name
  claim     = kubernetes_persistent_volume_claim_v1.shared.metadata[0].name
  eks       = try(var.claim_release.eks, null)
}

resource "kubernetes_role_binding_v1" "collector_view" {
  count = var.collector == null ? 0 : 1

  metadata {
    name      = var.collector.name
    namespace = kubernetes_namespace_v1.app.metadata[0].name
    labels    = var.labels
  }

  role_ref {
    api_group = "rbac.authorization.k8s.io"
    kind      = "ClusterRole"
    name      = "view"
  }

  subject {
    kind      = "ServiceAccount"
    name      = var.collector.name
    namespace = var.collector.namespace
  }
}
