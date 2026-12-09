# The runners (slice 6 of #388): one Cloud Run job and one runner account for each identity,
# the planner and the applier of each layer. The core runs the job of the identity of each
# job (internal/gcprunner). An ID token proves the account, not the execution, so each
# identity has its own account: the code of a plan can get an ID token of the planner, never
# one of an applier. Phase 2: the image exists only after the installer copied it into the
# registry of the home (runner_image_digest).

locals {
  # The layers that the control plane applies above 00-bootstrap: orchestrator.Layers
  # without 00-bootstrap, which the person applies.
  runner_layers = ["10-network", "20-cluster", "30-data", "40-platform", "50-app"]

  # The identity of each runner, as internal/gcprunner names it, and the end of the ID of its
  # runner account, clanker-<env>-core-<end>. A service account ID has 30 characters at most,
  # and clanker-<env>-core has 26 with an environment name of 13, so the end has 3.
  runner_ends = merge(
    { planner = "rp" },
    { for layer in local.runner_layers : "applier-${layer}" => "r${split("-", layer)[0]}" },
  )

  runners = var.runner_image_digest == null ? {} : local.runner_ends

  # The network tag of the jobs, which the egress rules of the runners target.
  runner_tag = "${local.name}-runner"

  # The egress rules of the runners come before every other rule of the home, which has
  # priority 1000: the allow rules at 10 and the deny at 11.
  runner_allow_priority = 10
  runner_deny_priority  = 11

  # private.googleapis.com and restricted.googleapis.com, the ranges of Private Google Access.
  google_api_ranges = ["199.36.153.8/30", "199.36.153.4/30"]

  # The name of the runner container: the setting gives it to the core, which sets the
  # address of the core and the token of the job in this container only.
  runner_container = "runner"

  # The core sets the timeout of each execution to the time left of the credential of the
  # job, at most the apply grant of 1 hour, and 10 minutes. A run without that override gets
  # 75 minutes.
  runner_timeout = "4500s"

  # The core gets on each job only what internal/gcprunner calls.
  # roles/run.jobsExecutorWithOverrides holds run.jobs.run, run.jobs.runWithOverrides and
  # run.executions.cancel. The launcher watches the execution with run.executions.get, which
  # no executor role holds: roles/run.viewer on the job reads the job, its executions and
  # their tasks, and changes nothing (https://cloud.google.com/run/docs/reference/iam/roles).
  #
  # The core gets no role on the runner accounts. Google asks for iam.serviceAccounts.actAs
  # on the service identity to create or update a job, which the person does, and not to
  # execute one (https://cloud.google.com/run/docs/configuring/jobs/service-identity). An
  # override cannot change the account of a job.
  core_job_roles = ["roles/run.jobsExecutorWithOverrides", "roles/run.viewer"]
  core_job_bindings = {
    for pair in setproduct(keys(local.runners), local.core_job_roles) :
    "${pair[0]}/${pair[1]}" => { identity = pair[0], role = pair[1] }
  }
}

# The runner accounts have no role anywhere: any program of a job, also the code of a pull
# request in a plan, can get the token of the account of its job from the metadata server.
# The runner gets the credential of its job from the core instead. Cloud Run pulls the image
# with its service agent and writes the logs itself, so the account needs no role for either.
resource "google_service_account" "runner" {
  for_each = local.runners

  account_id   = "${local.name}-${each.value}"
  display_name = "S.R.C. runner ${each.key} ${var.env_name}"
  description  = "The runner of the jobs of ${each.key} of the environment ${var.env_name}. It has no role."

  depends_on = [google_project_service.home]
}

# One task with no retry: a retry of an apply would apply again. The image is the runner
# index by its digest; Cloud Run runs its linux/amd64 image. The job sets no command, so the
# entry point of the image runs, as on Fargate: clanker runner --data /var/lib/clanker-runner.
#
# Memory: the filesystem of Cloud Run is in memory. The runner writes the unpacked checkout,
# the plan and the copies of the state there. OpenTofu links each provider from the cache of
# the image, which is not in memory, and copies none. tofu validate of 40-platform, with the
# google, helm and kubernetes providers, peaks at about 240 MB for all its processes. 2 GiB is
# what the runner task on Fargate has.
#
# Direct VPC egress puts the task in the subnet of the home. Only the traffic to private
# ranges goes through the network: the address of the load balancer, where the runner
# reaches the core at the name of the dashboard. That name is in the public zone of the home,
# so it resolves to the address of the load balancer wherever Cloud Run asks. The Google APIs
# and the registries are reached directly. The tag of the job puts each task under the egress
# rules of the runners.
resource "google_cloud_run_v2_job" "runner" {
  for_each = local.runners

  name     = "${local.name}-${each.key}"
  location = var.region
  # The removal destroys the jobs.
  deletion_protection = false

  template {
    task_count = 1

    template {
      service_account       = google_service_account.runner[each.key].email
      execution_environment = "EXECUTION_ENVIRONMENT_GEN2"
      max_retries           = 0
      timeout               = local.runner_timeout

      containers {
        name  = local.runner_container
        image = "${local.image_registry}/runner@${var.runner_image_digest}"

        resources {
          limits = {
            cpu    = "1"
            memory = "2Gi"
          }
        }
      }

      vpc_access {
        egress = "PRIVATE_RANGES_ONLY"

        network_interfaces {
          network    = var.network
          subnetwork = var.subnet
          tags       = [local.runner_tag]
        }
      }
    }
  }

  depends_on = [
    google_project_service.home,
    google_compute_firewall.runner_core,
    google_compute_firewall.runner_apis,
    google_compute_firewall.runner_deny,
  ]
}

# The egress of the runners. The planner runs the code of a pull request, and that code can
# open a connection to any address that the task reaches. In the subnet that is every
# private address of the home, also the Private Service Connect endpoint of Cloud SQL, which
# no ingress rule protects. On AWS the security group of the database admits only the core;
# here the runners may reach the load balancer on 443, and through it the core, and nothing
# else of the network. Slice 8 adds an allow rule for the private endpoint of the GKE control
# plane.
#
# Egress rules can target the network tags of a Cloud Run job, and an execution has the tags
# that its job had when it started; an override of the core cannot change them
# (https://cloud.google.com/run/docs/configuring/vpc-direct-vpc). With PRIVATE_RANGES_ONLY the
# traffic to public addresses, the registries and the Google APIs at their public addresses,
# does not enter the network, so these rules do not touch it. VPC firewall rules do not apply to the packets to and from
# the metadata server, where the runner gets its ID token ("Always allowed traffic",
# https://cloud.google.com/firewall/docs/firewalls). That page says it of VMs; the pages of
# Cloud Run say nothing of the metadata server and Direct VPC egress, so the live run checks it.
#
# The allow rules have priority 10 and the deny 11, so that only a rule of the network with a
# priority below 10 can open more. A hierarchical firewall policy of the organization or of
# a folder comes before every rule of the network.
resource "google_compute_firewall" "runner_core" {
  name        = "${local.name}-runner-lb"
  network     = var.network
  description = "The runners of the S.R.C. environment ${var.env_name} to the load balancer of the core"
  direction   = "EGRESS"
  priority    = local.runner_allow_priority

  destination_ranges = ["${google_compute_address.load_balancer.address}/32"]
  target_tags        = [local.runner_tag]

  allow {
    protocol = "tcp"
    ports    = ["443"]
  }

  depends_on = [google_project_service.home]
}

# Only the Google APIs answer in the ranges of Private Google Access. When the network of the
# person resolves googleapis.com to them, the calls of the runner to the Google APIs enter the
# network, and without this rule the deny would block them. An endpoint of Private Service
# Connect for the Google APIs at an address of the network is not covered.
resource "google_compute_firewall" "runner_apis" {
  name        = "${local.name}-runner-apis"
  network     = var.network
  description = "The runners of the S.R.C. environment ${var.env_name} to the Google APIs through Private Google Access"
  direction   = "EGRESS"
  priority    = local.runner_allow_priority

  destination_ranges = local.google_api_ranges
  target_tags        = [local.runner_tag]

  allow {
    protocol = "tcp"
    ports    = ["443"]
  }

  depends_on = [google_project_service.home]
}

resource "google_compute_firewall" "runner_deny" {
  name        = "${local.name}-runner-deny"
  network     = var.network
  description = "No other address of the network for the runners of the S.R.C. environment ${var.env_name}"
  direction   = "EGRESS"
  priority    = local.runner_deny_priority

  destination_ranges = ["0.0.0.0/0"]
  target_tags        = [local.runner_tag]

  deny {
    protocol = "all"
  }

  depends_on = [google_project_service.home]
}

resource "google_cloud_run_v2_job_iam_member" "core" {
  for_each = local.core_job_bindings

  location = var.region
  name     = google_cloud_run_v2_job.runner[each.value.identity].name
  role     = each.value.role
  member   = google_service_account.core.member
}

locals {
  # CLANKER_GCP_RUNNER, as parseGCPRunner in cmd/clanker reads it. The unique ID of an
  # account is the sub claim of its ID tokens: the core compares it, because a new account
  # can get the email of a deleted one.
  runner_setting = jsonencode({
    project   = var.project_id
    region    = var.region
    container = local.runner_container
    runners = {
      for identity, job in google_cloud_run_v2_job.runner : identity => {
        job       = job.name
        email     = google_service_account.runner[identity].email
        unique_id = google_service_account.runner[identity].unique_id
      }
    }
  })
}
