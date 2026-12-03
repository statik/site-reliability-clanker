variable "env_name" {
  description = "Environment name, for example aws-sandbox."
  type        = string
}

variable "state_location" {
  description = "Name of the S3 bucket that holds OpenTofu state."
  type        = string
}

variable "region" {
  description = "AWS region of the environment."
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
  description = "EC2 instance type of the worker nodes. Its architecture must match node_ami_type."
  type        = string
  default     = "t4g.medium"
}

variable "node_ami_type" {
  description = "EKS AMI type: AL2023_ARM_64_STANDARD (Graviton) or AL2023_x86_64_STANDARD."
  type        = string
  default     = "AL2023_ARM_64_STANDARD"
}

variable "required_tags" {
  description = <<-EOT
    Tags that the organization requires on what an account creates, for example through a
    service control policy that refuses a create without them. The provider puts them on
    each resource of this layer, with the clanker_* tags, which win on a clash. The launch
    template of the nodes puts the same tags on each node instance and its volumes. The
    installer finds them, and the core gives them to each layer from its setting
    CLANKER_AWS_LAYER_VARIABLES. Never write them into a file in the public repository.
  EOT
  type        = map(string)
  default     = {}
}

variable "cluster_api_cidrs" {
  description = <<-EOT
    IPv4 address ranges outside the network that reach the API server on port 443: the
    access ranges of the installation (access_cidrs of the home stack), from which people
    reach the network. The ranges of the network always reach it. The home stack gives them
    in CLANKER_AWS_LAYER_VARIABLES. Never write them into a file in the public repository.
  EOT
  type        = list(string)
  default     = []
  nullable    = false

  validation {
    condition = alltrue([
      for cidr in var.cluster_api_cidrs :
      can(cidrhost(cidr, 0)) && !strcontains(cidr, ":") && cidrsubnet(cidr, 0, 0) == cidr
    ])
    error_message = "Each item of cluster_api_cidrs must be an IPv4 address range with no host bits."
  }
}

variable "cluster_api_security_group_ids" {
  description = <<-EOT
    Security groups whose members reach the API server on port 443: the core, the runners
    and the router of the home stack. The home stack gives them in
    CLANKER_AWS_LAYER_VARIABLES. Never write them into a file in the public repository.
  EOT
  type        = list(string)
  default     = []
  nullable    = false

  validation {
    condition = alltrue([
      for group in var.cluster_api_security_group_ids : can(regex("^sg-[0-9a-f]+$", group))
    ])
    error_message = "Each item of cluster_api_security_group_ids must be the ID of a security group."
  }
}

variable "operator_principal_arn" {
  description = <<-EOT
    ARN of the IAM role or IAM user of the operator, for example the role that the owner
    signs in with. It becomes a cluster admin, so that the operator can remove the layers
    above this one with their own credentials. Give the role ARN
    (arn:aws:iam::<account>:role/<path><name>), not a session ARN
    (arn:aws:sts::<account>:assumed-role/...). Do not give the role that applies this
    layer: EKS makes that role a cluster admin already, and a second entry fails.
    Empty: no entry.
  EOT
  type        = string
  default     = ""

  validation {
    condition = (
      var.operator_principal_arn == ""
      || can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:(role|user)/.+$", var.operator_principal_arn))
    )
    error_message = "operator_principal_arn must be empty or an IAM role or user ARN (not STS)."
  }
}
