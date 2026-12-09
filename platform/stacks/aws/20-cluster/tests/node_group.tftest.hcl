# The node group and its launch template in modules/aws/cluster. All ARNs, IDs and tag
# values are fakes.

mock_provider "aws" {
  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }

  mock_data "aws_default_tags" {
    defaults = {
      tags = { clanker_env = "test-env", clanker_layer = "20-cluster", clanker_ttl = "168" }
    }
  }

  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }

  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::000000000000:role/clanker-workload/test-role" }
  }

  mock_resource "aws_eks_cluster" {
    defaults = {
      certificate_authority = [{ data = "dGVzdA==" }]
    }
  }

  mock_resource "aws_launch_template" {
    defaults = { id = "lt-00000000", latest_version = 1 }
  }
}

variables {
  name                     = "clanker-test-env"
  kubernetes_version       = "1.36"
  node_image_version       = ""
  node_count               = 2
  node_size                = "t4g.medium"
  ami_type                 = "AL2023_ARM_64_STANDARD"
  subnet_ids               = ["subnet-0000000a", "subnet-0000000b"]
  endpoint_public_access   = false
  role_path                = "/clanker-workload/"
  permissions_boundary_arn = "arn:aws:iam::000000000000:policy/test-boundary"
  scope_policy_arn         = "arn:aws:iam::000000000000:policy/clanker-test-env-scope-workload"
  access_entries           = {}
}

# The provider of the layer merges the required tags and the clanker_* tags into its default
# tags, and aws_default_tags reads them back. The launch template must copy them to the
# instances and the volumes, which the default tags do not reach.
run "launch_template_carries_the_default_tags" {
  command = plan

  module {
    source = "../../../modules/aws/cluster"
  }

  override_data {
    target = data.aws_default_tags.current
    values = {
      tags = {
        test-required-key = "test-required-value"
        clanker_env       = "test-env"
        clanker_layer     = "20-cluster"
        clanker_ttl       = "168"
      }
    }
  }

  assert {
    condition = (
      toset([for spec in aws_launch_template.node.tag_specifications : spec.resource_type])
      == toset(["instance", "volume"])
    )
    error_message = "The launch template must tag the instances and the volumes."
  }

  assert {
    condition = alltrue([
      for spec in aws_launch_template.node.tag_specifications :
      length(spec.tags) == 4 && spec.tags["test-required-key"] == "test-required-value"
      && spec.tags["clanker_env"] == "test-env" && spec.tags["clanker_layer"] == "20-cluster"
      && spec.tags["clanker_ttl"] == "168"
    ])
    error_message = "Each tag specification must carry the default tags of the provider."
  }

  assert {
    condition = (
      length(aws_launch_template.node.block_device_mappings) == 1
      && aws_launch_template.node.block_device_mappings[0].device_name == "/dev/xvda"
      && aws_launch_template.node.block_device_mappings[0].ebs[0].volume_size == 20
      && aws_launch_template.node.block_device_mappings[0].ebs[0].volume_type == "gp3"
    )
    error_message = "The root disk of a node must be 20 GiB of gp3, set in the launch template."
  }

  assert {
    condition = (
      aws_launch_template.node.metadata_options[0].http_tokens == "required"
      && aws_launch_template.node.metadata_options[0].http_put_response_hop_limit == 1
    )
    error_message = "The nodes must require IMDSv2 with a hop limit of 1, so no pod reaches the node role."
  }

  assert {
    condition = (
      aws_eks_node_group.default.launch_template[0].id == aws_launch_template.node.id
      && aws_eks_node_group.default.ami_type == "AL2023_ARM_64_STANDARD"
      && aws_eks_node_group.default.instance_types == tolist(["t4g.medium"])
    )
    error_message = "The node group must use the template, the AMI type and the instance type."
  }
}

# In a VPC that another account shares, the default security group belongs to the owner and
# EKS refuses a node group that would use it.
run "launch_template_names_the_cluster_security_group" {
  command = plan

  module {
    source = "../../../modules/aws/cluster"
  }

  assert {
    condition = (
      aws_launch_template.node.vpc_security_group_ids
      == toset([aws_eks_cluster.this.vpc_config[0].cluster_security_group_id])
    )
    error_message = "The launch template must name the cluster security group, and no other."
  }

  assert {
    condition     = length(aws_launch_template.node.network_interfaces) == 0
    error_message = "The security group must not be on a network interface of the template."
  }
}

# EKS Pod Identity tags the session with the cluster, the namespace and the service account
# of the pod. The role of the EFS CSI driver trusts only its controller in this cluster; the
# roles of EKS and of the nodes keep the trust of their service.
run "only_the_efs_csi_controller_of_this_cluster_gets_its_role" {
  command = plan

  module {
    source = "../../../modules/aws/cluster"
  }

  assert {
    condition = (
      toset([
        for c in data.aws_iam_policy_document.service_trust["efs-csi"].statement[0].condition :
        "${c.test} ${c.variable}=${join(",", c.values)}"
        ]) == toset([
        "StringEquals aws:RequestTag/eks-cluster-name=clanker-test-env",
        "StringEquals aws:RequestTag/kubernetes-namespace=kube-system",
        "StringEquals aws:RequestTag/kubernetes-service-account=efs-csi-controller-sa",
      ])
    )
    error_message = "The role of the EFS CSI driver must trust only its controller in this cluster."
  }

  assert {
    condition = toset([
      for association in aws_eks_addon.efs_csi_driver.pod_identity_association :
      association.service_account
    ]) == toset(["efs-csi-controller-sa"])
    error_message = "The add-on must give the role to the service account that the trust names."
  }

  assert {
    condition = alltrue([
      for role in ["cluster", "node"] :
      length(data.aws_iam_policy_document.service_trust[role].statement[0].condition) == 0
    ])
    error_message = "The roles of EKS and of the nodes must keep the trust of their service."
  }
}

# The scope of 00-bootstrap keeps the EKS calls of each role to this cluster (#356). A role
# without it keeps the rights of AmazonEKSWorkerNodePolicy on every cluster of the account.
run "each_role_gets_the_scope_of_the_cluster" {
  command = plan

  module {
    source = "../../../modules/aws/cluster"
  }

  assert {
    condition     = toset(keys(aws_iam_role_policy_attachment.scope)) == toset(keys(aws_iam_role.this))
    error_message = "Each role of the module must get the scope policy."
  }

  assert {
    condition = alltrue([
      for key, attachment in aws_iam_role_policy_attachment.scope :
      attachment.policy_arn == var.scope_policy_arn && attachment.role == aws_iam_role.this[key].name
    ])
    error_message = "Each role must get the scope policy that 20-cluster gives."
  }
}

run "other_ami_types_are_refused" {
  command = plan

  module {
    source = "../../../modules/aws/cluster"
  }

  variables {
    ami_type = "BOTTLEROCKET_ARM_64"
  }

  expect_failures = [var.ami_type]
}
