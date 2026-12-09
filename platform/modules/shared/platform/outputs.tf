output "packs" {
  value = {
    for name in var.packs : name => {
      namespace           = module.pack[name].namespace
      workloads_namespace = module.pack[name].workloads_namespace
      secret_name         = module.pack[name].secret_name
      shared_volume_claim = module.pack[name].shared_volume_claim
    }
  }
  description = "The objects of each pack by its name: its namespace (the name of the pack, with the label clanker.dev/application=true), its namespace <name>-workloads or \"\", the Secret <name>-db with the credential of its database role, and its ReadWriteMany claim."
}

output "database_passwords" {
  value       = { for name in var.packs : name => module.pack[name].database_password }
  sensitive   = true
  description = "The password of the database role of each pack, for the hosts of host packs on AWS (docs/PACKS.md E.6). The layer keeps it in its state already."
}

output "gateway_name" {
  value       = local.gateway_name
  description = "Name of the Gateway that the routes of the application attach to."
}

output "gateway_namespace" {
  value       = kubernetes_namespace_v1.gateway.metadata[0].name
  description = "Namespace of the Gateway."
}

output "public_address" {
  value       = local.public_address
  description = "Address that serves the application. Empty while the load balancer has none."
}

output "public_port" {
  value       = var.public_port
  description = "Port of the public listener."
}

output "app_domain" {
  value       = var.app_domain
  description = "Domain of the host names of the applications. Empty: no application has a host name."
}

output "envoy_service" {
  value       = "${local.envoy_namespace}/${local.envoy_service_name}"
  description = "Namespace and name of the Service of Envoy."

  # Envoy Gateway makes the Service from the Gateway of this release. A caller that waits for
  # the Service, such as the wait of 40-platform on AWS, must start after the release.
  depends_on = [helm_release.gateway]
}

output "collector_namespace" {
  value       = try(kubernetes_namespace_v1.observe[0].metadata[0].name, "")
  description = "Namespace of the collector. Empty when there is no collector."
}

# A pack whose Secret <name>-inputs another tool supplies has no revision here: the layer
# writes no inputs of it, and the core gives none after its next start.
output "pack_inputs_revision" {
  value = tomap({
    for name, revision in var.pack_inputs_revision : name => revision
    if !contains(var.drift.external_secrets, "${name}/${name}-inputs")
  })
  description = "Revision of the inputs of each pack that this apply wrote into <name>-inputs."
}
