# The objects of each application pack: its namespaces, its claim, and its database and
# role, which only the cluster can make on every target (module pack). The Jobs of the
# databases and the administrator credential are in the namespace of the platform. The
# namespace of an application gets only the Secret of its role.
locals {
  platform_namespace = "clanker-platform"

  # psql 15 or later, for \getenv. Only the client: the server can have another version.
  # 17.11-alpine
  psql_image = "postgres@sha256:e5d2edd28b1f8d40a0a6c0c9cdc545b19b56a0d5d88f94bc11a97d970d4700d0"
}

resource "kubernetes_namespace_v1" "platform" {
  metadata {
    name        = local.platform_namespace
    labels      = merge(local.labels, lookup(local.kept_labels, local.platform_namespace, {}))
    annotations = lookup(local.kept_annotations, local.platform_namespace, null)
  }
}

module "pack" {
  source   = "./pack"
  for_each = toset(var.packs)

  name                = each.key
  workloads_namespace = contains(var.workloads_namespaces, each.key)
  labels              = local.labels
  platform_namespace  = kubernetes_namespace_v1.platform.metadata[0].name

  postgres = {
    host    = var.postgres_host
    port    = var.postgres_port
    sslmode = var.postgres_sslmode
    admin   = "postgres"
  }
  postgres_admin_password = var.postgres_admin_password
  psql_image              = local.psql_image
  rwx_storage_class       = var.rwx_storage_class
  shared_fs_capacity_gb   = var.shared_fs_capacity_gb

  inputs          = lookup(var.pack_inputs, each.key, {})
  inputs_revision = lookup(var.pack_inputs_revision, each.key, 0)
  drift           = var.drift

  collector = local.collector_count == 0 ? null : {
    name      = kubernetes_service_account_v1.collector[0].metadata[0].name
    namespace = kubernetes_namespace_v1.observe[0].metadata[0].name
  }

  claim_release = var.claim_release
}
