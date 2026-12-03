# The machine of each host pack (docs/PACKS.md part E). The control plane writes the line
# hosts of terraform.tfvars from the manifests of the host packs of the environment: the
# instance type and the size of the data volume of each. Each host pack is also in packs,
# so it has its database and role; module.pack of the shared module makes them.

variable "hosts" {
  description = "The host packs of the environment by name, with the instance type and the size of the data volume in GiB."
  type = map(object({
    instance_type = string
    data_gb       = number
  }))
  default = {}

  validation {
    condition     = alltrue([for name in keys(var.hosts) : contains(var.packs, name)])
    error_message = "Each host pack must be in packs too: its database and its role come from there."
  }
}

module "host" {
  source   = "../../../modules/aws/host"
  for_each = var.hosts

  env_name      = var.env_name
  region        = var.region
  name          = each.key
  instance_type = each.value.instance_type
  data_gb       = each.value.data_gb

  vpc_id = local.network.network_id
  # The first private subnet: the volume and the instance are in one zone, and a later
  # change of the list of subnets does not move the host.
  subnet_id = local.network.private_subnet_ids[0]

  postgres_security_group_id = local.data.postgres_security_group_id
  postgres_port              = local.data.postgres_port
  database_password          = module.platform.database_passwords[each.key]

  permissions_boundary_arn = local.bootstrap.permission_guard
  workload_role_path       = local.bootstrap.workload_role_path
}

output "hosts" {
  description = "The host of each host pack: the instance, its private address and zone, its security group, its data volume and the path of its parameters."
  value = {
    for name, host in module.host : name => {
      instance_id       = host.instance_id
      private_address   = host.private_address
      availability_zone = host.availability_zone
      security_group_id = host.security_group_id
      data_volume_id    = host.data_volume_id
      parameter_path    = host.parameter_path
    }
  }
}
