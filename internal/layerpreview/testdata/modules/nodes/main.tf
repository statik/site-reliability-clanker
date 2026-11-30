variable "size" {
  type = string
}

variable "instances" {
  type = number
}

variable "subnets" {
  type    = list(string)
  default = []
}

variable "database" {
  type    = bool
  default = true
}

resource "aws_eks_node_group" "this" {
  cluster_name   = "example"
  instance_types = [var.size]
  subnet_ids     = var.subnets

  scaling_config {
    desired_size = var.instances
    min_size     = var.instances
    max_size     = var.instances
  }
}

resource "aws_db_instance" "this" {
  count = var.database ? 1 : 0

  engine         = "postgres"
  instance_class = "db.t4g.micro"
  multi_az       = false
}

resource "aws_launch_template" "nodes" {
  name_prefix = "example-"
}
