# The inputs that a person gives when the pack is installed, such as a licence
# (deploy.inputs of the manifest). The values are ephemeral and reach the Secret only
# through a write-only argument, so no plan file and no state of this layer holds them. The
# chart of the pack reads the Secret <name>-inputs by name.

variable "inputs" {
  type        = map(string)
  sensitive   = true
  ephemeral   = true
  default     = {}
  description = "Inputs of the pack by their key. Ephemeral: no plan and no state holds them."
}

variable "inputs_revision" {
  type        = number
  default     = 0
  description = "Revision of the inputs: a keyed hash of the values from the core, 1 or more. The Secret is written again when it changes. 0: the pack has no inputs and no Secret <name>-inputs."
}

resource "kubernetes_secret_v1" "inputs" {
  count = var.inputs_revision > 0 ? 1 : 0

  metadata {
    name      = "${var.name}-inputs"
    namespace = kubernetes_namespace_v1.app.metadata[0].name
    labels    = var.labels
  }

  data_wo          = var.inputs
  data_wo_revision = var.inputs_revision

  lifecycle {
    precondition {
      condition     = length(var.inputs) > 0
      error_message = "The pack ${var.name} has a revision of its inputs and no input: the core gives both from the settings CLANKER_PACK_<NAME>_<KEY>."
    }
  }
}
