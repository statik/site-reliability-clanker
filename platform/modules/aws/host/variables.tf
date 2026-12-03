variable "env_name" {
  description = "Environment name. It is in the names of the role, the group and the parameters."
  type        = string
}

variable "region" {
  description = "Region of the environment, for the ARNs of the parameters and the KMS condition."
  type        = string
}

variable "name" {
  description = "Name of the host pack. The host and its parts have it in their names."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{0,30}$", var.name))
    error_message = "name must be the name of a pack."
  }
}

variable "instance_type" {
  description = "EC2 instance type of the host, one of the types of the core (internal/pack/host.go)."
  type        = string

  validation {
    condition     = contains(keys(local.architectures), var.instance_type)
    error_message = "instance_type must be r7g.large, t4g.xlarge, m7g.xlarge, r7i.large, t3.xlarge or m7i.xlarge."
  }
}

variable "data_gb" {
  description = "Size of the data volume in GiB."
  type        = number

  validation {
    condition     = var.data_gb >= 20 && var.data_gb <= 2000 && floor(var.data_gb) == var.data_gb
    error_message = "data_gb must be a whole number from 20 to 2000."
  }
}

variable "vpc_id" {
  description = "VPC of the environment."
  type        = string
}

variable "subnet_id" {
  description = "Private subnet of the host. The instance and the data volume are in its zone."
  type        = string
}

variable "postgres_security_group_id" {
  description = "Security group of PostgreSQL of 30-data. The host gets a rule there."
  type        = string
}

variable "postgres_port" {
  description = "Port of PostgreSQL."
  type        = number
}

variable "database_password" {
  description = "Password of the database role of the pack, from 40-platform."
  type        = string
  sensitive   = true
}

variable "permissions_boundary_arn" {
  description = "Permission boundary of the instance role: the boundary of the agent roles."
  type        = string
}

variable "workload_role_path" {
  description = "IAM path of the roles of this environment, /clanker-workload/<env>/."
  type        = string
}
