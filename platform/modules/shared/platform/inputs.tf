# The inputs that a person gives when a pack is installed, such as a licence
# (deploy.inputs of the manifest). The core reads them from its settings and gives them to
# each job. The module of each pack writes them into its Secret <name>-inputs
# (pack/inputs.tf).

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
