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
  description = "DNS name of the load balancer that serves the application."
  value       = module.load_balancer.address

  # The first apply waits for the address. A later plan reads it, and the Service can lose it.
  precondition {
    condition = module.load_balancer.address != ""
    error_message = format(
      "The Envoy Service %s has no load balancer address yet. Read the events of the Service.",
      module.platform.envoy_service,
    )
  }
}

output "public_port" {
  description = "Port of the public listener."
  value       = module.platform.public_port
}

output "app_domain" {
  description = "Domain of the host names of the applications. Empty: this target has none yet."
  value       = module.platform.app_domain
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
