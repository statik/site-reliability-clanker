# The repository of the images of a release: the runner image and the images of the
# application, below image_registry. A destroy deletes the images with the repository.

resource "google_artifact_registry_repository" "core" {
  repository_id = local.name
  location      = var.region
  format        = "DOCKER"
  mode          = "STANDARD_REPOSITORY"
  description   = "The release images of the S.R.C. control plane ${var.env_name}"

  # Each release copies its images again with their tags, so an image without a tag is one
  # whose tag a newer push took.
  cleanup_policies {
    id     = "delete-untagged"
    action = "DELETE"

    condition {
      tag_state  = "UNTAGGED"
      older_than = "86400s"
    }
  }

  depends_on = [google_project_service.home]
}

# Cloud Run runs images of Artifact Registry, Docker Hub and the GitHub registry only, and
# Keycloak publishes its image on quay.io. Artifact Registry pulls it through this remote
# repository and keeps a copy, by the same digest.
resource "google_artifact_registry_repository" "quay" {
  repository_id = "${local.name}-quay"
  location      = var.region
  format        = "DOCKER"
  mode          = "REMOTE_REPOSITORY"
  description   = "quay.io, for the image of Keycloak"

  remote_repository_config {
    description = "quay.io"

    docker_repository {
      custom_repository {
        uri = "https://quay.io"
      }
    }
  }

  depends_on = [google_project_service.home]
}

locals {
  registry_host  = "${var.region}-docker.pkg.dev"
  image_registry = "${local.registry_host}/${var.project_id}/${google_artifact_registry_repository.core.repository_id}"
}
