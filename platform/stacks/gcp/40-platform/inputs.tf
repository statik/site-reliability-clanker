# The inputs of the packs, such as a licence. The core gives both variables to each job from
# its settings CLANKER_PACK_<NAME>_<KEY>; modules/shared/platform/pack/inputs.tf has the rest.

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
  description = "Revision of the inputs of each pack: a keyed hash of the values from the core. The Secret <name>-inputs is written again when it changes."
}
