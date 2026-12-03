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
    the paths of the first HTTP check and of the primary check, the configuration files, the
    hook after_start ("" for none), the variable of the database password ("" for none), the
    variables of the install of the packages, the inputs (their key and kind), and the time
    limit of a step. The loader of the core checks each value; the patterns here keep the
    lines of the plan of deploy.sh whole.
  EOT
  type = object({
    port                       = number
    data_path                  = string
    units                      = list(string)
    ping_path                  = string
    primary_path               = string
    files                      = list(object({ source = string, path = string, mode = string }))
    after_start                = string
    database_password_variable = string
    install_environment        = map(string)
    inputs                     = list(object({ key = string, kind = string }))
    timeout_seconds            = number
  })

  validation {
    condition     = var.deploy.timeout_seconds >= 60 && var.deploy.timeout_seconds <= 3600
    error_message = "deploy.timeout_seconds must be from 60 to 3600."
  }

  validation {
    condition = alltrue([
      for name, value in var.deploy.install_environment :
      can(regex("^[A-Z][A-Z0-9_]{0,63}$", name)) &&
      can(regex("^[A-Za-z0-9._-]{1,64}$", value))
    ])
    error_message = "Each variable of deploy.install_environment must be a name in capitals with a value of letters, digits, dots, dashes or underscores."
  }

  validation {
    condition = alltrue([
      for input in var.deploy.inputs :
      can(regex("^[a-z][a-z0-9-]{0,62}$", input.key)) &&
      contains(["text", "file", "generated"], input.kind)
    ])
    error_message = "Each input of deploy.inputs must have a key in lower case and the kind text, file or generated."
  }

  validation {
    condition = alltrue([
      for kind in ["text", "file"] :
      length([for input in var.deploy.inputs : input if input.kind == kind]) <= 1
    ])
    error_message = "A host takes one licence file and one licence key: deploy.inputs has at most one input of the kind text and one of the kind file."
  }
}

variable "clanker_command" {
  description = "The clanker program of the runner, which runs `clanker host run`."
  type        = string
}

variable "inputs_revision" {
  description = "Revision of the inputs of the pack that the core wrote into the parameters of the host, 0 for none. A new revision runs the step licence."
  type        = number
  default     = 0

  validation {
    condition     = var.inputs_revision >= 0 && floor(var.inputs_revision) == var.inputs_revision
    error_message = "inputs_revision must be a whole number of 0 or more."
  }
}
