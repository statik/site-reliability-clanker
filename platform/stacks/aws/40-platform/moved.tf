# The control plane writes this file. Before the layer had several packs, the objects of its
# one pack were in the module platform itself. These moves take them into the module of the
# first pack, paperboat, with no change. A move of an object that is not in the state does
# nothing.

moved {
  from = module.platform.kubernetes_namespace_v1.app
  to   = module.platform.module.pack["paperboat"].kubernetes_namespace_v1.app
}

moved {
  from = module.platform.kubernetes_namespace_v1.workloads
  to   = module.platform.module.pack["paperboat"].kubernetes_namespace_v1.workloads
}

moved {
  from = module.platform.kubernetes_persistent_volume_claim_v1.shared
  to   = module.platform.module.pack["paperboat"].kubernetes_persistent_volume_claim_v1.shared
}

moved {
  from = module.platform.kubernetes_role_binding_v1.collector_view
  to   = module.platform.module.pack["paperboat"].kubernetes_role_binding_v1.collector_view
}

moved {
  from = module.platform.random_password.database
  to   = module.platform.module.pack["paperboat"].random_password.database
}

moved {
  from = module.platform.kubernetes_secret_v1.database_job
  to   = module.platform.module.pack["paperboat"].kubernetes_secret_v1.database_job
}

moved {
  from = module.platform.kubernetes_config_map_v1.database_job
  to   = module.platform.module.pack["paperboat"].kubernetes_config_map_v1.database_job
}

moved {
  from = module.platform.kubernetes_job_v1.database
  to   = module.platform.module.pack["paperboat"].kubernetes_job_v1.database
}

moved {
  from = module.platform.kubernetes_secret_v1.database
  to   = module.platform.module.pack["paperboat"].kubernetes_secret_v1.database
}

moved {
  from = kubernetes_role_v1.runbook
  to   = kubernetes_role_v1.runbook["paperboat"]
}

moved {
  from = kubernetes_role_binding_v1.runbook
  to   = kubernetes_role_binding_v1.runbook["paperboat"]
}

moved {
  from = kubernetes_role_binding_v1.debugger
  to   = kubernetes_role_binding_v1.debugger["paperboat"]
}
