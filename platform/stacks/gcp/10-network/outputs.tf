output "network_id" {
  description = "ID of the existing VPC network."
  value       = var.existing_network_id
}

output "private_subnet_ids" {
  description = "The existing subnet, for the nodes, the data services and the internal load balancer."
  value       = [var.existing_subnet_id]
}

output "public_subnet_ids" {
  description = "Empty: the load balancer is internal."
  value       = []
}

output "image_registry" {
  description = "Registry host and path prefix. An image is <image_registry>/paperboat:<version>."
  value       = var.image_registry
}

output "zones" {
  description = "Zones that the environment uses."
  value       = slice(sort(data.google_compute_zones.available.names), 0, var.zone_count)
}

output "pods_range_name" {
  description = "Name of the secondary subnet range for pods."
  value       = var.pods_range_name
}

output "services_range_name" {
  description = "Name of the secondary subnet range for Kubernetes services."
  value       = var.services_range_name
}

output "private_services_range_name" {
  description = "Name of the range that is allocated for private services access."
  value       = data.google_compute_global_address.private_services.name
}

output "gateway_address" {
  description = "Internal IP address of the load balancer of the gateway."
  value       = google_compute_address.gateway.address
}

output "gateway_address_name" {
  description = "Name of the address resource of the gateway, for the annotation of the Envoy Service."
  value       = google_compute_address.gateway.name
}
