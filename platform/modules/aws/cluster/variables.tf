variable "name" {
  description = "Cluster name. Also the prefix of the IAM role names."
  type        = string
}

variable "kubernetes_version" {
  description = "Kubernetes minor version, for example 1.36."
  type        = string
}

variable "node_image_version" {
  description = "EKS AMI release version for the nodes. Empty means the latest for the version."
  type        = string
}

variable "node_count" {
  description = "Number of worker nodes."
  type        = number
}

variable "node_size" {
  description = "EC2 instance type of the worker nodes. Its architecture must match ami_type."
  type        = string
}

variable "ami_type" {
  description = <<-EOT
    EKS AMI type of the nodes. The launch template names the root volume of Amazon Linux 2023,
    so only the AL2023 standard types are allowed.
  EOT
  type        = string

  validation {
    condition     = contains(["AL2023_ARM_64_STANDARD", "AL2023_x86_64_STANDARD"], var.ami_type)
    error_message = "ami_type must be AL2023_ARM_64_STANDARD or AL2023_x86_64_STANDARD."
  }
}

variable "subnet_ids" {
  description = "Private subnets for the control plane network interfaces and the nodes."
  type        = list(string)
}

variable "endpoint_public_access" {
  description = <<-EOT
    Whether the API server has a public endpoint as well as the private one. 20-cluster
    gives false (#398). A test of the module gives true for a cluster as it ran before.
  EOT
  type        = bool
}

variable "role_path" {
  description = "IAM path for the cluster, node and pod roles."
  type        = string
}

variable "permissions_boundary_arn" {
  description = "Permission boundary to put on each IAM role that this module creates."
  type        = string
}

variable "scope_policy_arn" {
  description = <<-EOT
    ARN of the policy of Deny statements that keeps the cluster, node and pod roles to this
    cluster: clanker-<env>-scope-workload of 00-bootstrap. Each role of this module gets it.
  EOT
  type        = string
}

variable "access_entries" {
  description = <<-EOT
    Kubernetes access for IAM principals. The key is a static label. `policy` is the name of an
    EKS access policy, for example AmazonEKSViewPolicy. An empty `namespaces` list gives the
    policy cluster scope. `kubernetes_groups` are the groups of the principal in Kubernetes:
    an entry with groups and no policy has only the rights that role bindings give the groups.
  EOT
  type = map(object({
    principal_arn     = string
    policy            = optional(string, "")
    namespaces        = optional(list(string), [])
    kubernetes_groups = optional(list(string), [])
  }))

  validation {
    condition = alltrue([
      for entry in values(var.access_entries) :
      entry.policy != "" || length(entry.kubernetes_groups) > 0
    ])
    error_message = "Each access entry needs a policy, Kubernetes groups or both."
  }

  validation {
    condition = alltrue([
      for entry in values(var.access_entries) :
      entry.policy != "" || length(entry.namespaces) == 0
    ])
    error_message = "An access entry without a policy cannot name namespaces."
  }
}
