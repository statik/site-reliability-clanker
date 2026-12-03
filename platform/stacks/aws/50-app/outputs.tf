# The revision of the inputs of each host pack that this apply brought to its host with the
# step licence. The core compares it with the revision that it wrote, and opens the work
# item pack-inputs when they differ (docs/PACKS.md E.12).
output "host_inputs_revision" {
  value       = var.host_inputs_revision
  description = "The input host_inputs_revision of this apply: the revision of the inputs of each host pack that the step licence brought to its host."
}
