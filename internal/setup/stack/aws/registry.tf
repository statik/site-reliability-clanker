# The repository of the runner image, and the repository of the images of the application,
# whose prefix is the input image_registry of the layers. A destroy deletes the images with
# each repository.

resource "aws_ecr_repository" "runner" {
  name                 = "${local.name}/runner"
  image_tag_mutability = "MUTABLE"
  force_delete         = true

  image_scanning_configuration {
    scan_on_push = true
  }
}

# platform/stacks/aws/10-network: an image of the application is
# <image_registry>/<application_name>:<version>.
resource "aws_ecr_repository" "application" {
  name                 = "${local.name}/${var.application_name}"
  image_tag_mutability = "MUTABLE"
  force_delete         = true

  image_scanning_configuration {
    scan_on_push = true
  }
}

locals {
  image_registry = "${split("/", aws_ecr_repository.application.repository_url)[0]}/${local.name}"
}

# The lifecycle policies of the two repositories. ECR expires an image within 24 hours after
# it meets a rule. An image that the tags of a rule match is never expired by a rule of a
# lower priority (a higher number), and an image that an image index references is never
# expired before the index.
#
# Runner: one tag for each release. Rule 1 matches the exact tag of the release that phase 2
# applied, the image of the task definition of the runners: one image at most has that tag,
# so the count of 1 is never passed and no later rule expires it, also after a downgrade to
# an image that was pushed long ago. Rule 2 keeps the tagged images of the last
# runner_releases_kept releases by the time of their push. Rule 3 expires untagged images,
# such as an image whose tag a new push of the same release took.
#
# Application: its tags are the versions of the application, the same in each release, and
# the layer 50-app deploys a version by its tag. No rule matches a tagged image, so each
# version stays. A new release moves each tag to its own image, and rule 1 expires the image
# that lost its tag.
locals {
  expire_untagged = {
    description = "Expire untagged images one day after their push"
    selection = {
      tagStatus   = "untagged"
      countType   = "sinceImagePushed"
      countUnit   = "days"
      countNumber = 1
    }
    action = { type = "expire" }
  }
  runner_lifecycle_rules = [for rule in [
    var.runner_image_tag == null ? null : {
      rulePriority = 1
      description  = "Keep the runner image of the release that runs"
      selection = {
        tagStatus      = "tagged"
        tagPatternList = [var.runner_image_tag]
        countType      = "imageCountMoreThan"
        countNumber    = 1
      }
      action = { type = "expire" }
    },
    {
      rulePriority = 2
      description  = "Keep the runner images of the last ${var.runner_releases_kept} releases"
      selection = {
        tagStatus      = "tagged"
        tagPatternList = ["*"]
        countType      = "imageCountMoreThan"
        countNumber    = var.runner_releases_kept
      }
      action = { type = "expire" }
    },
    merge(local.expire_untagged, { rulePriority = 3 }),
  ] : rule if rule != null]
}

resource "aws_ecr_lifecycle_policy" "runner" {
  repository = aws_ecr_repository.runner.name
  policy     = jsonencode({ rules = local.runner_lifecycle_rules })
}

resource "aws_ecr_lifecycle_policy" "application" {
  repository = aws_ecr_repository.application.name
  policy     = jsonencode({ rules = [merge(local.expire_untagged, { rulePriority = 1 })] })
}
