# The rules of drift (modules/shared/drift, docs/PLAN.md section 5.8): the patterns that the
# Kubernetes provider ignores, the labels and annotations that a namespace keeps, and the
# Secret of the inputs of a pack that another tool supplies. The runs use mock Kubernetes
# and Helm providers. All values are fakes.

mock_provider "kubernetes" {}
mock_provider "helm" {}

variables {
  name                = "harbor"
  workloads_namespace = true
  labels              = { clanker_env = "local", clanker_layer = "40-platform" }
  platform_namespace  = "clanker-platform"
  postgres = {
    host    = "db.example.com"
    port    = 5432
    sslmode = "require"
    admin   = "postgres"
  }
  postgres_admin_password = "test-admin-password"
  psql_image              = "postgres@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  rwx_storage_class       = "shared-rwx"
  shared_fs_capacity_gb   = 1
}

run "the_rules_become_patterns_of_the_provider" {
  command = plan

  module {
    source = "../../../modules/shared/drift"
  }

  variables {
    file = "tests/drift-rules.json"
  }

  assert {
    condition     = output.ignore_labels == ["^policy\\.kyverno\\.io/", "^team$"]
    error_message = "A prefix must match each key of the prefix, and a key only itself."
  }

  assert {
    condition     = output.ignore_annotations == ["^policies\\.kyverno\\.io/last-applied-patches$"]
    error_message = "The delegated annotation must be one exact key."
  }

  assert {
    condition = output.platform == {
      namespace_labels      = { harbor = { "policy.example.com/owner" = "payments" } }
      namespace_annotations = { harbor = { "example.com/contact" = "team-a" } }
      external_secrets      = ["harbor/harbor-inputs"]
    }
    error_message = "The two kept entries of harbor must merge, and the supplied Secret must be listed."
  }
}

run "no_file_means_no_rules" {
  command = plan

  module {
    source = "../../../modules/shared/drift"
  }

  variables {
    file = "tests/no-such-rules.json"
  }

  assert {
    condition = (length(output.ignore_labels) == 0 && length(output.ignore_annotations) == 0
    && length(output.platform.external_secrets) == 0)
    error_message = "Without a file the provider must ignore nothing."
  }
}

run "a_namespace_keeps_its_labels_and_a_supplied_secret_is_not_made" {
  command = apply

  module {
    source = "../../../modules/shared/platform/pack"
  }

  variables {
    inputs          = { license-file = "fake-licence-text" }
    inputs_revision = 12345
    drift = {
      namespace_labels = {
        harbor           = { "policy.example.com/owner" = "payments" }
        harbor-workloads = { "policy.example.com/owner" = "research" }
      }
      namespace_annotations = { harbor = { "example.com/contact" = "team-a" } }
      external_secrets      = ["harbor/harbor-inputs"]
    }
  }

  assert {
    condition = kubernetes_namespace_v1.app.metadata[0].labels == tomap({
      clanker_env                = "local"
      clanker_layer              = "40-platform"
      "clanker.dev/application"  = "true"
      "policy.example.com/owner" = "payments"
    })
    error_message = "The namespace of the pack must keep the label of the rules beside its own."
  }

  assert {
    condition     = kubernetes_namespace_v1.app.metadata[0].annotations == tomap({ "example.com/contact" = "team-a" })
    error_message = "The namespace of the pack must keep the annotation of the rules."
  }

  assert {
    condition     = kubernetes_namespace_v1.workloads[0].metadata[0].labels["policy.example.com/owner"] == "research"
    error_message = "The workloads namespace must keep its own label of the rules."
  }

  assert {
    condition     = length(kubernetes_secret_v1.inputs) == 0
    error_message = "The platform must not make a Secret that another tool supplies, also when the core gives inputs."
  }
}

run "without_rules_a_namespace_has_no_annotations" {
  command = apply

  module {
    source = "../../../modules/shared/platform/pack"
  }

  assert {
    condition     = kubernetes_namespace_v1.app.metadata[0].annotations == null
    error_message = "Without kept annotations the namespace must set none, so an existing namespace shows no change."
  }
}
