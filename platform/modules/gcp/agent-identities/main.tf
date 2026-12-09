locals {
  layers = ["10-network", "20-cluster", "30-data", "40-platform", "50-app"]

  # The account ID is clanker-<env>-<suffix>. Google Cloud allows 30 characters, so the
  # suffix has 8 characters at most and env_name has 13 at most.
  account_suffixes = merge(
    { observer = "observer", planner = "planner", debugger = "debugger" },
    { for layer in local.layers : "applier-${layer}" => "apply-${split("-", layer)[0]}" },
  )

  account_prefix = "clanker-${var.env_name}"

  # A custom role ID has 64 characters at most and holds letters, digits, underscores and
  # periods, not hyphens. env_name has 13 characters at most, so this ID has 36 at most. The
  # name is built here, not read from the role, so the offline permission check can tie each
  # binding to the permissions of the role.
  address_labels_role_id = "clanker_${replace(var.env_name, "-", "_")}_address_labels"
  address_labels_role    = "projects/${var.project_id}/roles/${local.address_labels_role_id}"

  # The members of the agent identities and of the node account, known before the apply.
  own_members = [
    for suffix in concat(values(local.account_suffixes), ["node"]) :
    "serviceAccount:${local.account_prefix}-${suffix}@${var.project_id}.iam.gserviceaccount.com"
  ]

  observer_roles = [
    "roles/artifactregistry.reader",
    "roles/cloudsql.viewer",
    "roles/compute.viewer",
    "roles/container.viewer",
    "roles/file.viewer",
    "roles/logging.viewer",
    "roles/monitoring.viewer",
  ]

  # Roles on the whole project. No role here reads or changes a secret, a bucket or a key:
  # the agent identities get those on the resources of this environment only (see below), so
  # they cannot reach the secrets, buckets and keys of the home of the control plane.
  project_roles = {
    observer = local.observer_roles
    planner  = concat(local.observer_roles, ["roles/iam.securityReviewer"])
    debugger = ["roles/container.clusterViewer"]
    # 10-network makes only the internal address of the gateway in the existing subnet:
    # compute.addresses.createInternal and compute.subnetworks.use. It changes no network,
    # firewall or load balancer, and no Artifact Registry repository. The provider also calls
    # compute.addresses.setLabels after the insert. The custom role holds only that
    # permission: roles/compute.publicIpAdmin would allow external addresses too.
    "applier-10-network" = [
      "roles/compute.networkUser",
      "roles/compute.viewer",
      local.address_labels_role,
    ]
    "applier-20-cluster" = [
      "roles/compute.viewer",
      "roles/container.admin",
    ]
    # cloudsql.viewer lists and reads instances and operations, and changes nothing. The
    # changes are in scoped_bindings.
    "applier-30-data" = [
      "roles/cloudsql.viewer",
      "roles/compute.networkViewer",
      "roles/container.admin",
      "roles/file.editor",
    ]
    "applier-40-platform" = [
      "roles/container.admin",
    ]
    "applier-50-app" = [
      "roles/container.developer",
    ]
  }

  project_bindings = merge([
    for identity, roles in local.project_roles : {
      for role in roles : "${identity}/${role}" => { identity = identity, role = role }
    }
  ]...)

  # 30-data names its Cloud SQL instance clanker-<env>-30-<name>-<suffix>. A Cloud SQL
  # instance name cannot be used again for a week after a delete, so the name has a random
  # suffix and the condition tests a prefix. env_name has no part "core" and no part of two
  # digits, so this prefix matches no instance of another environment and no instance
  # clanker-<env>-core-* of the home of the control plane. The condition has no clause for
  # the project: a permission that Cloud SQL checks on the project, or on a resource that
  # IAM Conditions do not cover (users, databases), is not granted, so it fails closed.
  # 30-data needs no user right: Cloud SQL sets the password of postgres on create.
  sql_instance_prefix = "${local.account_prefix}-30-"

  scoped_bindings = {
    "applier-30-data/roles/cloudsql.admin" = {
      identity    = "applier-30-data"
      role        = "roles/cloudsql.admin"
      title       = "clanker-cloud-sql-of-30-data"
      description = "Only the Cloud SQL instances whose name starts with ${local.sql_instance_prefix}."
      expression  = "resource.name.startsWith(\"projects/${var.project_id}/instances/${local.sql_instance_prefix}\")"
    }
  }

  # The state of this environment is below <env_name>/ in the state bucket. The gcs backend
  # with the prefix <env_name>/<layer> keeps the state of a layer in
  # <env_name>/<layer>/default.tfstate and its lock in <env_name>/<layer>/default.tflock.
  # Objects are listed on the bucket, so the read condition also matches the bucket.
  state_bucket_resource = "projects/_/buckets/${var.state_bucket}"
  state_objects         = "${local.state_bucket_resource}/objects/${var.env_name}/"

  state_read = join(" || ", [
    "resource.name == \"${local.state_bucket_resource}\"",
    "resource.name.startsWith(\"${local.state_objects}\")",
  ])

  # The planner takes the lock of a layer for its plan: an object <layer>/default.tflock.
  state_lock = join(" && ", [
    "resource.name.startsWith(\"${local.state_objects}\")",
    "resource.name.endsWith(\".tflock\")",
  ])

  # The bucket policy keeps the members of one role with one condition (title, description
  # and expression) in one binding. The reads of the planner and of the appliers have the
  # same condition, so they are one binding. Each write has its own condition and title.
  state_read_binding = {
    role        = "roles/storage.objectViewer"
    title       = "clanker-state-of-${var.env_name}"
    description = "Only the state of the environment ${var.env_name}."
    expression  = local.state_read
  }

  # As on AWS, an applier reads the state of every layer (terraform_remote_state) and writes
  # only the state and the lock of its own layer. The slash at the end of the prefix keeps
  # out a name that only starts with the name of the layer.
  state_bindings = merge(
    {
      "planner/read" = merge(local.state_read_binding, { identity = "planner" })
      "planner/lock" = {
        identity    = "planner"
        role        = "roles/storage.objectUser"
        title       = "clanker-state-locks-of-${var.env_name}"
        description = "Only the state of the environment ${var.env_name}."
        expression  = local.state_lock
      }
    },
    {
      for layer in local.layers :
      "applier-${layer}/read" => merge(local.state_read_binding, { identity = "applier-${layer}" })
    },
    {
      for layer in local.layers : "applier-${layer}/write" => {
        identity    = "applier-${layer}"
        role        = "roles/storage.objectUser"
        title       = "clanker-state-of-${var.env_name}-${layer}"
        description = "Only the state of the layer ${layer} of the environment ${var.env_name}."
        expression  = "resource.name.startsWith(\"${local.state_objects}${layer}/\")"
      }
    },
  )

  # The admin password of the database of 30-data: 30-data writes it, and the planner and
  # 40-platform read it.
  secret_roles = {
    planner = [
      "roles/secretmanager.secretAccessor",
      "roles/secretmanager.viewer",
    ]
    "applier-30-data" = [
      "roles/secretmanager.secretAccessor",
      "roles/secretmanager.secretVersionManager",
      "roles/secretmanager.viewer",
    ]
    "applier-40-platform" = [
      "roles/secretmanager.secretAccessor",
      "roles/secretmanager.viewer",
    ]
  }

  secret_bindings = merge([
    for identity, roles in local.secret_roles : {
      for role in roles : "${identity}/${role}" => { identity = identity, role = role }
    }
  ]...)

  denied_permissions = [
    "cloudresourcemanager.googleapis.com/projects.delete",
    "cloudresourcemanager.googleapis.com/projects.setIamPolicy",
    "iam.googleapis.com/roles.create",
    "iam.googleapis.com/roles.delete",
    "iam.googleapis.com/roles.update",
    "iam.googleapis.com/serviceAccountKeys.create",
    "iam.googleapis.com/serviceAccounts.create",
    "iam.googleapis.com/serviceAccounts.delete",
    "iam.googleapis.com/serviceAccounts.getAccessToken",
    "iam.googleapis.com/serviceAccounts.getOpenIdToken",
    "iam.googleapis.com/serviceAccounts.implicitDelegation",
    "iam.googleapis.com/serviceAccounts.setIamPolicy",
    "iam.googleapis.com/serviceAccounts.signBlob",
    "iam.googleapis.com/serviceAccounts.signJwt",
  ]
}

resource "google_service_account" "agent" {
  for_each = local.account_suffixes

  project      = var.project_id
  account_id   = "${local.account_prefix}-${each.value}"
  display_name = "Clanker ${var.env_name} ${each.key}"
}

# The control plane mints a short access token for each job (generateAccessToken). Only its
# service account can: the binding is authoritative for the role, so OpenTofu removes any
# other member.
resource "google_service_account_iam_binding" "broker_token_creator" {
  for_each = google_service_account.agent

  service_account_id = each.value.name
  role               = "roles/iam.serviceAccountTokenCreator"
  members            = [var.broker_principal]

  lifecycle {
    precondition {
      condition     = !contains(local.own_members, var.broker_principal)
      error_message = "broker_principal must be the service account of the control plane, not an agent identity or the node account."
    }
  }
}

resource "google_project_iam_custom_role" "address_labels" {
  project     = var.project_id
  role_id     = local.address_labels_role_id
  title       = "Clanker ${var.env_name} address labels"
  description = "Sets the labels of an address. 10-network needs it after it makes the address."
  permissions = ["compute.addresses.setLabels"]
}

resource "google_project_iam_member" "project" {
  for_each = local.project_bindings

  project = var.project_id
  role    = each.value.role
  member  = google_service_account.agent[each.value.identity].member

  depends_on = [google_project_iam_custom_role.address_labels]
}

resource "google_project_iam_member" "scoped" {
  for_each = local.scoped_bindings

  project = var.project_id
  role    = each.value.role
  member  = google_service_account.agent[each.value.identity].member

  condition {
    title       = each.value.title
    description = each.value.description
    expression  = each.value.expression
  }
}

resource "google_storage_bucket_iam_member" "state" {
  for_each = local.state_bindings

  bucket = var.state_bucket
  role   = each.value.role
  member = google_service_account.agent[each.value.identity].member

  condition {
    title       = each.value.title
    description = each.value.description
    expression  = each.value.expression
  }

  lifecycle {
    precondition {
      condition     = !startswith(var.state_bucket, "${local.account_prefix}-core")
      error_message = "state_bucket must not be a bucket of the home of the control plane (${local.account_prefix}-core*)."
    }
  }
}

resource "google_secret_manager_secret_iam_member" "postgres_admin" {
  for_each = local.secret_bindings

  project   = var.project_id
  secret_id = var.postgres_admin_secret
  role      = each.value.role
  member    = google_service_account.agent[each.value.identity].member
}

# GKE nodes run as this account. It is not an agent identity and no token is minted for it.
resource "google_service_account" "node" {
  project      = var.project_id
  account_id   = "${local.account_prefix}-node"
  display_name = "Clanker ${var.env_name} GKE nodes"
}

resource "google_project_iam_member" "node" {
  for_each = toset([
    "roles/artifactregistry.reader",
    "roles/container.defaultNodeServiceAccount",
  ])

  project = var.project_id
  role    = each.key
  member  = google_service_account.node.member
}

# 20-cluster makes the node pool with the node account.
resource "google_service_account_iam_member" "cluster_applier_uses_node" {
  service_account_id = google_service_account.node.name
  role               = "roles/iam.serviceAccountUser"
  member             = google_service_account.agent["applier-20-cluster"].member
}

# Creating a deny policy needs roles/iam.denyAdmin, which Google Cloud grants only on the
# organization. Without it the person can choose deny_guard = false.
resource "google_iam_deny_policy" "guard" {
  count = var.deny_guard ? 1 : 0

  parent       = urlencode("cloudresourcemanager.googleapis.com/projects/${var.project_id}")
  name         = "${local.account_prefix}-agent-guard"
  display_name = "Clanker ${var.env_name}: agent identities cannot change IAM or mint credentials"

  rules {
    description = "No agent identity can change IAM, make keys or impersonate an account."

    deny_rule {
      denied_principals = [
        for account in google_service_account.agent :
        "principal://iam.googleapis.com/projects/-/serviceAccounts/${account.email}"
      ]
      denied_permissions = local.denied_permissions
    }
  }
}
