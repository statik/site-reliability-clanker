# The stand-in for modules/shared/app: one resource and no application. aws-core-check.sh puts
# it in the place of modules/shared/app, so that the module of each pack in its generated file
# app-<name>.tf calls it.
variable "app" {
  type = any
}

variable "platform" {
  type = any
}

variable "pack" {
  type = any
}

variable "pack_dir" {
  type = string
}

variable "admin_token" {
  type      = string
  sensitive = true
  default   = ""
}

resource "terraform_data" "layer" {
  input = "${var.platform.cloud}-${var.pack.namespace}-${var.app.name}"
}

output "url" {
  value = null
}

output "version" {
  value = null
}
