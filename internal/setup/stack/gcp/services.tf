# The APIs of the home. A removal leaves them enabled: other environments and other people
# of the project can use them, and an enabled API that is not used costs nothing.

locals {
  services = toset([
    # The core calls Gemini on Vertex AI.
    "aiplatform.googleapis.com",
    "artifactregistry.googleapis.com",
    # The proof of the removal searches the resources of the environment.
    "cloudasset.googleapis.com",
    "certificatemanager.googleapis.com",
    "compute.googleapis.com",
    "dns.googleapis.com",
    "iam.googleapis.com",
    # The tunnel of the desktop app.
    "iap.googleapis.com",
    # The runners of slice 6 are Cloud Run jobs.
    "run.googleapis.com",
    "secretmanager.googleapis.com",
    "sqladmin.googleapis.com",
    # The installer imports the image of the core through a bucket.
    "storage.googleapis.com",
  ])
}

resource "google_project_service" "home" {
  for_each = local.services

  service            = each.key
  disable_on_destroy = false
}
