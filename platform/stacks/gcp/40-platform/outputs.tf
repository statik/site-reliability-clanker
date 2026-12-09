output "packs" {
  value       = module.platform.packs
  description = "The objects of each pack by its name: its namespace, its namespace <name>-workloads or \"\", the Secret <name>-db with the credential of its database role, and its ReadWriteMany claim."
}

output "gateway_name" {
  description = "Name of the Gateway that the routes of the application attach to."
  value       = module.platform.gateway_name
}

output "gateway_namespace" {
  description = "Namespace of the Gateway."
  value       = module.platform.gateway_namespace
}

output "public_address" {
  description = "Internal IP address that serves the application, inside the network only."
  value       = module.platform.public_address
}

output "public_port" {
  value       = module.platform.public_port
  description = "Port of the public listener."
}

output "app_domain" {
  value       = module.platform.app_domain
  description = "Domain of the host names of the applications. Empty: this target has none yet."
}

output "targets" {
  value = {
    for name, pack in module.platform.packs : name => {
      application = pack.namespace
      data        = ""
      workloads   = pack.workloads_namespace
    }
  }
  description = "Where each pack runs, by the name of the pack: the namespace of its components and the namespace <name>-workloads or \"\". The data services are not in the cluster."
}

output "collector_namespace" {
  description = "Namespace of the collector. Empty when there is no collector."
  value       = module.platform.collector_namespace
}

output "pack_inputs_revision" {
  value       = module.platform.pack_inputs_revision
  description = "Revision of the inputs of each pack that this apply wrote into <name>-inputs: a keyed hash that tells nothing about a value. At each start the core compares it with the revision of its settings and opens a work item that applies the new inputs when they differ."
}
