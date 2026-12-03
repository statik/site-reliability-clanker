# The inputs that a person gives when a pack is installed, such as a licence
# (deploy.inputs of the manifest). The core reads them from its settings and gives them to
# each job. The values are ephemeral and reach the Secret only through a write-only
# argument, so no plan file and no state of this layer holds them. The chart of the pack
# reads the Secret <name>-inputs by name.

variable "pack_inputs" {
  type        = map(map(string))
  sensitive   = true
  ephemeral   = true
  default     = {}
  description = "Inputs of each pack, by the name of the pack and the key of the input. Ephemeral: no plan and no state holds them."
}

variable "pack_inputs_revision" {
  type        = map(number)
  default     = {}
  description = "Revision of the inputs of each pack that has inputs: a keyed hash of the values from the core, 1 or more. The Secret is written again when it changes. A pack with no entry gets no Secret <name>-inputs."

  validation {
    condition     = alltrue([for revision in values(var.pack_inputs_revision) : revision >= 1 && floor(revision) == revision])
    error_message = "Each revision in pack_inputs_revision must be a whole number of 1 or more."
  }
}

locals {
  inputs_revision = lookup(var.pack_inputs_revision, var.app_name, 0)
}

resource "kubernetes_secret_v1" "inputs" {
  count = local.inputs_revision > 0 ? 1 : 0

  metadata {
    name      = "${var.app_name}-inputs"
    namespace = kubernetes_namespace_v1.app.metadata[0].name
    labels    = local.labels
  }

  data_wo          = try(var.pack_inputs[var.app_name], {})
  data_wo_revision = local.inputs_revision

  lifecycle {
    precondition {
      condition     = length(try(var.pack_inputs[var.app_name], {})) > 0
      error_message = "The pack ${var.app_name} has a revision of its inputs and no input: the core gives both from the settings CLANKER_PACK_<NAME>_<KEY>."
    }
  }
}
