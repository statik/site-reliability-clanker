# The rules of drift of one environment, from the file platform/drift/<env>.json of the
# platform repository (docs/PLAN.md section 5.8). The file has two lists:
#
# - keep: labels and annotations of a namespace of 40-platform that the code keeps, because a
#   person chose "Keep this change" for a drift. The platform module merges them.
# - delegate: what another tool owns. The Kubernetes provider of each layer that reads the
#   rules ignores the delegated label and annotation keys, on every object it manages and
#   in the plan and the apply alike. The platform does not make a delegated Secret.
#
# The core checks the file in each pull request that changes it. A file that is not JSON
# stops the plan. No file means no rules.

terraform {
  required_version = ">= 1.10"
}

variable "file" {
  type        = string
  description = "Path of the rules file of the environment, platform/drift/<env>.json. The file need not exist."
}

locals {
  rules    = jsondecode(fileexists(var.file) ? file(var.file) : "{}")
  keep     = lookup(local.rules, "keep", [])
  delegate = lookup(local.rules, "delegate", [])

  label_patterns      = flatten([for d in local.delegate : lookup(d, "labels", [])])
  annotation_patterns = flatten([for d in local.delegate : lookup(d, "annotations", [])])
  kept_namespaces     = distinct([for k in local.keep : k.namespace])
}

# A pattern is a key, or every key of a prefix such as policy.example.com/*. The provider
# takes regular expressions. A key has no character that a regular expression gives a
# meaning, except the dot.
output "ignore_labels" {
  value = [for p in local.label_patterns : (endswith(p, "/*")
    ? "^${replace(trimsuffix(p, "*"), ".", "\\.")}"
  : "^${replace(p, ".", "\\.")}$")]
  description = "Regular expressions of the delegated label keys, for ignore_labels of the Kubernetes provider."
}

output "ignore_annotations" {
  value = [for p in local.annotation_patterns : (endswith(p, "/*")
    ? "^${replace(trimsuffix(p, "*"), ".", "\\.")}"
  : "^${replace(p, ".", "\\.")}$")]
  description = "Regular expressions of the delegated annotation keys, for ignore_annotations of the Kubernetes provider."
}

output "platform" {
  value = {
    namespace_labels = {
      for ns in local.kept_namespaces : ns => merge(
        {}, [for k in local.keep : lookup(k, "labels", {}) if k.namespace == ns]...
      )
    }
    namespace_annotations = {
      for ns in local.kept_namespaces : ns => merge(
        {}, [for k in local.keep : lookup(k, "annotations", {}) if k.namespace == ns]...
      )
    }
    external_secrets = flatten([for d in local.delegate : lookup(d, "secrets", [])])
  }
  description = "The rules for the platform module: the kept labels and annotations of each namespace, and the Secrets <namespace>/<name> that another tool supplies."
}
