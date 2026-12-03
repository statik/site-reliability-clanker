# The machine of one host pack (docs/PACKS.md E.4): an instance of Ubuntu 24.04 in a
# private subnet, a data volume that survives a new instance, a security group, an
# instance role with a policy of its own, and the password of the database role of the
# pack as a parameter that only this host reads. The software comes from the steps of
# 50-app; the fixed documents of Run Command come with the debug reads and the runbooks.

locals {
  prefix = "clanker-${var.env_name}-${var.name}"

  # The CPU architecture of each instance type, as Canonical names its images.
  architectures = {
    "r7g.large" = "arm64", "t4g.xlarge" = "arm64", "m7g.xlarge" = "arm64",
    "r7i.large" = "amd64", "t3.xlarge" = "amd64", "m7i.xlarge" = "amd64",
  }
  image_parameter = format(
    "/aws/service/canonical/ubuntu/server/24.04/stable/current/%s/hvm/ebs-gp3/ami-id",
    local.architectures[var.instance_type],
  )

  parameter_path = "/clanker-host/${var.env_name}/${var.name}"
}

data "aws_partition" "current" {}

data "aws_caller_identity" "current" {}

data "aws_subnet" "host" {
  id = var.subnet_id
}

# The image when the instance is made. A later image does not replace the instance
# (ignore_changes below): security updates come from apt.
data "aws_ssm_parameter" "image" {
  name = local.image_parameter
}

data "aws_iam_policy_document" "trust" {
  statement {
    actions = ["sts:AssumeRole"]

    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

# The calls of the SSM agent, from the AWS managed policy for Systems Manager without its
# read of every parameter of the account, and the read of the parameters of this host.
# Content that the application runs on the host cannot reach the credentials: the steps
# of 50-app let only root reach the metadata address.
data "aws_iam_policy_document" "host" {
  statement {
    sid    = "TheAgentOfSystemsManager"
    effect = "Allow"
    actions = [
      "ec2messages:AcknowledgeMessage", "ec2messages:DeleteMessage", "ec2messages:FailMessage",
      "ec2messages:GetEndpoint", "ec2messages:GetMessages", "ec2messages:SendReply",
      "ssm:DescribeAssociation", "ssm:DescribeDocument", "ssm:GetDeployablePatchSnapshotForInstance",
      "ssm:GetDocument", "ssm:GetManifest", "ssm:ListAssociations", "ssm:ListInstanceAssociations",
      "ssm:PutComplianceItems", "ssm:PutConfigurePackageResult", "ssm:PutInventory",
      "ssm:UpdateAssociationStatus", "ssm:UpdateInstanceAssociationStatus",
      "ssm:UpdateInstanceInformation", "ssmmessages:CreateControlChannel",
      "ssmmessages:CreateDataChannel", "ssmmessages:OpenControlChannel",
      "ssmmessages:OpenDataChannel",
    ]
    resources = ["*"]
  }

  statement {
    sid     = "TheParametersOfThisHost"
    effect  = "Allow"
    actions = ["ssm:GetParameter", "ssm:GetParameters"]
    resources = [format("arn:%s:ssm:%s:%s:parameter%s/*", data.aws_partition.current.partition,
      var.region, data.aws_caller_identity.current.account_id, local.parameter_path,
    )]
  }

  statement {
    sid       = "DecryptThemThroughSystemsManager"
    effect    = "Allow"
    actions   = ["kms:Decrypt"]
    resources = ["*"]

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = ["ssm.${var.region}.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "host" {
  name                 = "${local.prefix}-host"
  path                 = var.workload_role_path
  assume_role_policy   = data.aws_iam_policy_document.trust.json
  permissions_boundary = var.permissions_boundary_arn
  max_session_duration = 3600
}

resource "aws_iam_role_policy" "host" {
  name   = "host"
  role   = aws_iam_role.host.id
  policy = data.aws_iam_policy_document.host.json
}

resource "aws_iam_instance_profile" "host" {
  name = "${local.prefix}-host"
  path = var.workload_role_path
  role = aws_iam_role.host.name
}

# No inbound rule here: 50-app opens the port of the application to the cluster nodes after
# the first user exists (docs/PACKS.md E.6). No SSH. Outbound: the network of the account
# can limit it; Posit, Ubuntu, Systems Manager and the licence service need TCP 443 and 80.
resource "aws_security_group" "host" {
  name        = "${local.prefix}-host"
  description = "Host of the pack ${var.name}"
  vpc_id      = var.vpc_id

  tags = { Name = "${local.prefix}-host" }
}

resource "aws_vpc_security_group_egress_rule" "out" {
  security_group_id = aws_security_group.host.id
  description       = "Outbound from the host"
  ip_protocol       = "-1"
  cidr_ipv4         = "0.0.0.0/0"
}

resource "aws_vpc_security_group_ingress_rule" "postgres" {
  security_group_id            = var.postgres_security_group_id
  description                  = "PostgreSQL from the host of ${var.name}"
  referenced_security_group_id = aws_security_group.host.id
  ip_protocol                  = "tcp"
  from_port                    = var.postgres_port
  to_port                      = var.postgres_port
}

resource "aws_instance" "host" {
  ami                    = data.aws_ssm_parameter.image.insecure_value
  instance_type          = var.instance_type
  subnet_id              = var.subnet_id
  vpc_security_group_ids = [aws_security_group.host.id]
  iam_instance_profile   = aws_iam_instance_profile.host.name

  # No public address and no key pair: Run Command is the only way in.
  associate_public_ip_address = false

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  maintenance_options {
    auto_recovery = "default"
  }

  root_block_device {
    volume_type = "gp3"
    volume_size = 30
    encrypted   = true
  }

  tags = { Name = "${local.prefix}-host" }

  # A new image or new user data never replaces the host: a new machine would lose the
  # state of the licence manager, and while the pack evaluates, that would be a second
  # copy (docs/PACKS.md E.12).
  lifecycle {
    ignore_changes = [ami, user_data, user_data_base64]
  }
}

resource "aws_ebs_volume" "data" {
  availability_zone = data.aws_subnet.host.availability_zone
  size              = var.data_gb
  type              = "gp3"
  encrypted         = true
  final_snapshot    = true

  tags = { Name = "${local.prefix}-data" }
}

# The steps of 50-app find the volume by its ID below /dev/disk/by-id, not by this name.
resource "aws_volume_attachment" "data" {
  device_name = "/dev/sdf"
  volume_id   = aws_ebs_volume.data.id
  instance_id = aws_instance.host.id
}

# The password is in the state of 40-platform already, as for the Secret <name>-db.
resource "aws_ssm_parameter" "database_password" {
  name  = "${local.parameter_path}/database-password"
  type  = "SecureString"
  value = var.database_password
}
