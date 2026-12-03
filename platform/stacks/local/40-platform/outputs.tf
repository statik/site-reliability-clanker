output "packs" {
  value       = module.platform.packs
  description = "The objects of each pack by its name: its namespace, its namespace <name>-workloads or \"\", the Secret <name>-db with the credential of its database role, and its ReadWriteMany claim."
}

output "gateway_name" {
  value       = module.platform.gateway_name
  description = "Name of the Gateway that the routes of the application attach to."
}

output "gateway_namespace" {
  value       = module.platform.gateway_namespace
  description = "Namespace of the Gateway."
}

output "public_address" {
  value       = module.platform.public_address
  description = "Address that serves the application."
}

output "public_port" {
  value       = module.platform.public_port
  description = "Port of the public listener."
}

output "app_domain" {
  value       = module.platform.app_domain
  description = "Domain of the host names of the applications. Names under it reach the gateway from the host and from a pod."
}

output "targets" {
  value = {
    for name, pack in module.platform.packs : name => {
      application = pack.namespace
      data        = local.data_outputs.data_namespace
      workloads   = pack.workloads_namespace
    }
  }
  description = "Where each pack runs, by the name of the pack: the namespace of its components, the namespace of its data services and the namespace <name>-workloads or \"\"."
}

output "collector_namespace" {
  value       = module.platform.collector_namespace
  description = "Namespace of the collector. Empty when there is no collector."
}

output "pack_inputs_revision" {
  value       = module.platform.pack_inputs_revision
  description = "Revision of the inputs of each pack that this apply wrote into <name>-inputs: a keyed hash that tells nothing about a value. At each start the core compares it with the revision of its settings and opens a work item that applies the new inputs when they differ."
}
