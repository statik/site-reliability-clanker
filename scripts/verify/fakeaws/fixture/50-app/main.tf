# Layer 50-app of the stand-in stacks of scripts/verify/aws-core-check.sh. It has the static
# shape of the real layer: the seed of the core writes app-<name>.tf of each pack beside it
# from the manifest of the pack, and that file calls modules/shared/app, in whose place the
# check puts the stand-in module of standin/. The stand-in module returns null for the URL
# and the version, and OpenTofu keeps no null output: with no app_url the verification after
# the apply has no application to check.
terraform {
  backend "s3" {
    endpoints                   = { s3 = "http://minio:9000" }
    use_path_style              = true
    skip_credentials_validation = true
    skip_requesting_account_id  = true
    skip_region_validation      = true
    skip_metadata_api_check     = true
  }
}

variable "env_name" {
  type = string
}

locals {
  app_platform = { cloud = "aws", env_name = var.env_name }
  admin_token  = ""
  packs        = { paperboat = { namespace = "paperboat" } }
}
