output "instance_id" {
  description = "ID of the instance of the host. Run Command reaches the host by it."
  value       = aws_instance.host.id
}

output "private_address" {
  description = "Private IPv4 address of the host, for the EndpointSlice of its route."
  value       = aws_instance.host.private_ip
}

output "availability_zone" {
  description = "Zone of the host and of its data volume."
  value       = data.aws_subnet.host.availability_zone
}

output "security_group_id" {
  description = "Security group of the host. 50-app opens the port of the application in it."
  value       = aws_security_group.host.id
}

output "data_volume_id" {
  description = "ID of the data volume. The steps find it below /dev/disk/by-id."
  value       = aws_ebs_volume.data.id
}

output "parameter_path" {
  description = "Path of the parameters that only this host reads."
  value       = local.parameter_path
}
