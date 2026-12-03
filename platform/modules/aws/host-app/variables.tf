variable "env_name" {
  description = "Environment name. It is in the name of the document and of the parameters."
  type        = string
}

variable "region" {
  description = "Region of the environment, for Run Command and the parameters of the host."
  type        = string
}

variable "name" {
  description = "Name of the host pack."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{0,30}$", var.name))
    error_message = "name must be the name of a pack."
  }
}

variable "release" {
  description = "Release of the application to install. Its record is releases/<release>.json of the pack."
  type        = string
}

variable "pack_dir" {
  description = "Directory of the pack in the platform repository, apps/<name>."
  type        = string
}

variable "database" {
  description = "PostgreSQL of 30-data. The database and the role of the pack have its name."
  type = object({
    host    = string
    port    = number
    sslmode = string
  })
}

variable "deploy" {
  description = <<-EOT
    The host fields of the manifest: the port, the data path, the units of the components,
    the path of the first HTTP check, the configuration files, the hook after_start ("" for
    none), the variable of the database password ("" for none), and the time limit of a step.
  EOT
  type = object({
    port                       = number
    data_path                  = string
    units                      = list(string)
    ping_path                  = string
    files                      = list(object({ source = string, path = string, mode = string }))
    after_start                = string
    database_password_variable = string
    timeout_seconds            = number
  })

  validation {
    condition     = var.deploy.timeout_seconds >= 60 && var.deploy.timeout_seconds <= 3600
    error_message = "deploy.timeout_seconds must be from 60 to 3600."
  }
}

variable "clanker_command" {
  description = "The clanker program of the runner, which runs `clanker host run`."
  type        = string
}

variable "inputs_revision" {
  description = "Revision of the inputs of the pack from the core, 0 for none. The step that brings inputs to a host is not built yet, so it must be 0."
  type        = number
  default     = 0
}
