variable "node_size" {
  type    = string
  default = "t4g.small"
}

variable "node_count" {
  type = number
}

variable "log_buckets" {
  type    = number
  default = 2
}

variable "zones" {
  type    = map(string)
  default = {}
}
