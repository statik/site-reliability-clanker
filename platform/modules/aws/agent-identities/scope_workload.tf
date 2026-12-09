# The scope of the roles that 20-cluster makes for EKS, the nodes and the EFS CSI driver,
# below /clanker-workload/<env>/. AWS and the controllers in the cluster use them, and their
# rights are the AWS managed policies in cluster_managed_policies (policies.tf), which act on
# every resource of the account. 20-cluster attaches this policy to each of the three roles,
# so 00-bootstrap must apply first (#356).
#
# AmazonEKSWorkerNodePolicy allows eks:DescribeCluster and eks-auth:AssumeRoleForPodIdentity
# on every cluster of the account. The agent of EKS Pod Identity on each node makes the second
# call with the node role. Both name the cluster, so this statement needs no tag.
#
# The network interfaces, security groups, load balancers, access points and image pulls are
# not scoped here: a Deny on them needs the calls of the VPC CNI, EKS and the controllers seen
# live first (platform/stacks/aws/workload-permissions.yaml).

data "aws_iam_policy_document" "scope_workload" {
  # As ClusterOfThisEnvironmentOnly in scope.tf, the statement passes cluster/<name>/*: for a
  # call on a cluster that exists, EKS can check a second resource of that form (#398). A
  # cluster name cannot contain "/", so the pattern names no other cluster.
  statement {
    sid           = "TheClusterOfThisEnvironmentOnly"
    effect        = "Deny"
    actions       = ["eks:*", "eks-auth:*"]
    not_resources = [local.env_cluster_arn, "${local.env_cluster_arn}/*"]
  }
}

resource "aws_iam_policy" "scope_workload" {
  name        = local.workload_scope_name
  description = "Keeps the roles of the EKS cluster of ${var.env_name} to that cluster."
  policy      = data.aws_iam_policy_document.scope_workload.json
}
