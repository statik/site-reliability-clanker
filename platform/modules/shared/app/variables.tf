variable "app" {
  type = object({
    # Name of the pack. The releases are <name>, <name>-platform and <name>-extras.
    name = string
    # Release of the application to run.
    version = string
    # Whether the pack has values files, an extras chart and release records.
    values  = bool
    extras  = bool
    records = bool
    # Helm timeout of an apply, in seconds.
    timeout_seconds = number
    # Keys of the Secret <name>-generated. Each gets a random value.
    secrets = list(string)
    # Helm value path to the value, as Helm --set reads it.
    settings = map(string)
    route = object({
      service = string
      port    = number
      # Path prefixes. Empty: every path.
      paths = list(string)
      # Request timeout. 0 is no timeout; null is the default of the gateway.
      timeout_seconds = number
      # A host name <name>.<app_domain> for the route, and every name below it.
      hostname = bool
      wildcard = bool
    })
  })
  description = "The application of the pack. The file app.tf of the stack writes it from the manifest."

  validation {
    condition     = can(regex("^[0-9]+[.][0-9]+[.][0-9]+(-[a-z][a-z0-9]*)?$", var.app.version))
    error_message = "app.version must be a release such as 1.2.3 or 1.2.0-bad."
  }
}

variable "platform" {
  type = object({
    # Target of the stack: local, aws, gcp or azure. It picks values-<cloud>.yaml.
    cloud = string
    # Registry host and path prefix for the images of the applications.
    image_registry = string
    # Name and namespace of the Gateway of 40-platform.
    gateway_name      = string
    gateway_namespace = string
    # Host name or IP address that serves the application with no host name of its own.
    public_address = string
    # Port of the public listener of 40-platform.
    public_port = number
    # Domain of the host names of 40-platform. Empty: no route has a host name.
    app_domain = string
  })
  description = "The inputs of the platform that every pack of the stack gets."

  validation {
    condition     = contains(["local", "aws", "gcp", "azure"], var.platform.cloud)
    error_message = "platform.cloud must be local, aws, gcp or azure."
  }
}

variable "pack" {
  type = object({
    # Namespace of the application: the name of the pack.
    namespace = string
    # Namespace <name>-workloads, or "".
    workloads_namespace = string
    # Secret <name>-db with the credential of the database role of the application.
    secret_name = string
    # ReadWriteMany claim of the application.
    shared_volume_claim = string
  })
  description = "The objects that 40-platform made for the pack (its output packs)."
}

variable "pack_dir" {
  type        = string
  description = "Directory of the deploy files of the pack, apps/<name> of the platform repository, as a path relative to the stack."
}

variable "admin_token" {
  type        = string
  sensitive   = true
  description = "Bearer token for fault injection in demo environments. Empty turns it off."
  default     = ""
}
