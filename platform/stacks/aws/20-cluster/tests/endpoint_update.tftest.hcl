# A cluster that exists must get its private endpoint in place (#398): a replacement would
# make a new, empty cluster. A mock provider cannot show a replacement, because the real
# provider decides it when it plans. These runs therefore use the real AWS provider of the
# layer, which never reaches AWS: it has keys that do not exist, it calls no API to check
# them, and each endpoint is a closed port of this machine. The plans do not refresh, and
# every data source and every resource of modules/aws/cluster except the cluster, the
# launch template and the node group have fixed values. The first run applies the module as
# the clusters before #398 ran: a public and a private endpoint.
#
# A new resource of the module must get an override_resource here: without one, the first
# run fails to create it at the closed port.

provider "aws" {
  region                      = "us-west-2"
  access_key                  = "AKIA0000000000000000"
  secret_key                  = "not-a-key"
  skip_credentials_validation = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
  skip_region_validation      = true

  endpoints {
    ec2 = "http://127.0.0.1:9"
    eks = "http://127.0.0.1:9"
    iam = "http://127.0.0.1:9"
    sts = "http://127.0.0.1:9"
  }
}

override_data {
  target = data.aws_partition.current
  values = { partition = "aws" }
}

override_data {
  target = data.aws_iam_policy_document.service_trust
  values = { json = "{}" }
}

override_data {
  target = data.aws_default_tags.current
  values = { tags = { clanker_env = "test-env", clanker_layer = "20-cluster" } }
}

override_resource {
  target = aws_iam_role.this
  values = { arn = "arn:aws:iam::000000000000:role/clanker-workload/test-env/role" }
}

override_resource { target = aws_iam_role_policy_attachment.this }
override_resource { target = aws_iam_role_policy_attachment.scope }
override_resource { target = aws_eks_addon.pod_identity_agent }
override_resource { target = aws_eks_addon.efs_csi_driver }
override_resource { target = aws_eks_access_entry.this }
override_resource { target = aws_eks_access_policy_association.this }

variables {
  name                     = "clanker-test-env"
  kubernetes_version       = "1.36"
  node_image_version       = ""
  node_count               = 2
  node_size                = "t4g.medium"
  ami_type                 = "AL2023_ARM_64_STANDARD"
  subnet_ids               = ["subnet-0000000a", "subnet-0000000b"]
  role_path                = "/clanker-workload/test-env/"
  permissions_boundary_arn = "arn:aws:iam::000000000000:policy/test-boundary"
  scope_policy_arn         = "arn:aws:iam::000000000000:policy/clanker-test-env-scope-workload"
  access_entries           = {}
}

# The cluster as it runs: made by an earlier apply, with a public and a private endpoint.
run "the_cluster_runs_with_a_public_endpoint" {
  command = apply

  module {
    source = "../../../modules/aws/cluster"
  }

  variables {
    endpoint_public_access = true
  }

  # The values that AWS gives a cluster of the module, where an override would make up
  # others.
  override_resource {
    target = aws_eks_cluster.this
    values = {
      id                    = "clanker-test-env"
      arn                   = "arn:aws:eks:us-west-2:000000000000:cluster/clanker-test-env"
      endpoint              = "https://ABCDEF0123456789.gr7.us-west-2.eks.amazonaws.com"
      certificate_authority = [{ data = "dGVzdA==" }]
      deletion_protection   = false
      region                = "us-west-2"
    }
  }

  override_resource {
    target = aws_launch_template.node
    values = {
      id              = "lt-0000000000000000a"
      arn             = "arn:aws:ec2:us-west-2:000000000000:launch-template/lt-0000000000000000a"
      default_version = 3
      latest_version  = 3
    }
  }

  override_resource {
    target = aws_eks_node_group.default
    values = {
      id              = "clanker-test-env:default"
      arn             = "arn:aws:eks:us-west-2:000000000000:nodegroup/clanker-test-env/default/1"
      release_version = "1.36.0-20261201"
    }
  }

  assert {
    condition     = aws_eks_cluster.this.vpc_config[0].endpoint_public_access
    error_message = "The first run must make the cluster as it ran before #398."
  }
}

# A replacement makes the ARN unknown in the plan, and the conditions then fail.
run "the_private_endpoint_changes_the_cluster_in_place" {
  command = plan

  module {
    source = "../../../modules/aws/cluster"
  }

  plan_options {
    refresh = false
  }

  variables {
    endpoint_public_access = false
  }

  assert {
    condition = (
      aws_eks_cluster.this.arn == "arn:aws:eks:us-west-2:000000000000:cluster/clanker-test-env" &&
      !aws_eks_cluster.this.vpc_config[0].endpoint_public_access &&
      aws_eks_cluster.this.vpc_config[0].endpoint_private_access
    )
    error_message = "The private endpoint must change the cluster in place."
  }

  assert {
    condition = (
      aws_launch_template.node.latest_version == 3 &&
      aws_eks_node_group.default.arn ==
      "arn:aws:eks:us-west-2:000000000000:nodegroup/clanker-test-env/default/1" &&
      aws_eks_node_group.default.launch_template[0].version == "3"
    )
    error_message = "The private endpoint must not change the nodes or their launch template."
  }
}
