# The steps of one host pack on its host (docs/PACKS.md E.5 and E.6), in 50-app. The deploy
# document clanker-<env>-deploy-<pack> holds deploy.sh and the plan of the release: the
# packages and runtimes of the release record, the configuration files of the pack with
# their placeholders filled, and the hook. terraform_data.host_step["install"] runs the
# document on the host with `clanker host run` when the document changes.
#
# The layer gets no ID of the host: the plan of the addition of a pack is made before
# 40-platform makes the host. `clanker host run` finds the instance and the data volume by
# their names when it runs, and gives the ID of the volume to the document.

locals {
  document_name  = "clanker-${var.env_name}-deploy-${var.name}"
  parameter_path = "/clanker-host/${var.env_name}/${var.name}"
  host_dir       = "/var/lib/clanker/${var.name}"

  record   = jsondecode(file("${var.pack_dir}/releases/${var.release}.json"))
  packages = local.record.packages
  runtimes = try(local.record.runtimes, [])

  # The executable of each runtime, by its placeholder. Each architecture of a runtime has
  # an entry; the precondition of the document checks that they name one executable.
  runtime_executables = {
    for runtime in local.runtimes : "RUNTIME_${upper(runtime.name)}" => runtime.executable...
  }

  # The values of the placeholders of the configuration files. The host has no route yet,
  # so the address of the server is empty.
  placeholders = merge({
    SERVER_ADDRESS   = ""
    DATABASE_HOST    = var.database.host
    DATABASE_PORT    = tostring(var.database.port)
    DATABASE_NAME    = var.name
    DATABASE_USER    = var.name
    DATABASE_SSLMODE = var.database.sslmode
    DATA_PATH        = var.deploy.data_path
  }, { for name, executables in local.runtime_executables : name => executables[0] })

  # The configuration files with their placeholders filled by replace(), never by a template:
  # a template could call functions of OpenTofu on the runner. Each file is cut at each
  # placeholder, the pattern of the loader (internal/pack/host.go), and joined again with
  # the values. A placeholder without a value stays, and a precondition refuses it.
  placeholder = "@@([A-Z][A-Z0-9_]{0,40})@@"
  cut         = "\u0001"
  file_texts  = [for file in var.deploy.files : file("${var.pack_dir}/${file.source}")]
  file_names = [
    for text in local.file_texts : [for match in regexall(local.placeholder, text) : match[0]]
  ]
  file_pieces = [
    for text in local.file_texts :
    split(local.cut, replace(text, "/${local.placeholder}/", local.cut))
  ]
  unknown_names = flatten([
    for names in local.file_names : setsubtract(names, keys(local.placeholders))
  ])
  rendered = [
    for i, pieces in local.file_pieces : join("", [
      for j, piece in pieces : j < length(local.file_names[i]) ? join("", [
        piece, lookup(local.placeholders, local.file_names[i][j], ""),
      ]) : piece
    ])
  ]

  # The plan of the release for deploy.sh: one line for each value. Each value is a name, a
  # number, a path or a URL of a pattern that the loader checked, or base64.
  plan = concat(
    [
      "pack ${var.name}",
      "version ${var.release}",
      "data ${var.deploy.data_path}",
      "port ${var.deploy.port}",
      "ping ${var.deploy.ping_path}",
      "region ${var.region}",
    ],
    [for unit in var.deploy.units : "unit ${unit}"],
    var.deploy.database_password_variable == "" ? [] : [format("password %s %s/%s",
      var.deploy.database_password_variable, local.parameter_path, "database-password",
    )],
    [for item in local.packages : "package ${item.name} ${item.arch} ${item.url} ${item.sha256}"],
    [for item in local.runtimes : "runtime ${item.name} ${item.arch} ${item.url} ${item.sha256}"],
    [
      for i, file in var.deploy.files :
      "file ${file.path} ${file.mode} ${base64encode(local.rendered[i])}"
    ],
    var.deploy.after_start == "" ? [] : [
      "after_start ${filebase64("${var.pack_dir}/${var.deploy.after_start}")}",
    ],
  )

  script = trimsuffix(file("${path.module}/deploy.sh"), "\n")

  # The commands of the document: a POSIX shell writes the script and the plan onto the host
  # and starts the script with bash. Run Command fills {{ step }} and {{ volume }}, whose
  # values its parameters limit.
  run_command = concat(
    ["#!/bin/sh", "set -eu", "umask 077", "mkdir -p ${local.host_dir}"],
    ["cat >${local.host_dir}/deploy.sh <<'CLANKER_SCRIPT'"], split("\n", local.script),
    ["CLANKER_SCRIPT"],
    ["cat >${local.host_dir}/plan <<'CLANKER_PLAN'"], local.plan, ["CLANKER_PLAN"],
    [format("exec bash %s/deploy.sh '{{ step }}' '{{ volume }}' %s/plan", local.host_dir,
    local.host_dir)],
  )

  document = jsonencode({
    schemaVersion = "2.2"
    description   = "The steps of the host pack ${var.name}, written by 50-app (docs/PACKS.md E.5)."
    parameters = {
      step = {
        type          = "String"
        description   = "The step to run."
        allowedValues = ["install"]
      }
      volume = {
        type           = "String"
        description    = "The ID of the data volume of the host."
        allowedPattern = "^vol-[0-9a-f]{8,17}$"
      }
    }
    mainSteps = [{
      action       = "aws:runShellScript"
      name         = "step"
      precondition = { StringEquals = ["platformType", "Linux"] }
      inputs = {
        timeoutSeconds = tostring(var.deploy.timeout_seconds)
        runCommand     = local.run_command
      }
    }]
  })

  # Run Command reads {{ name }} in the commands as a parameter: only the last line may
  # have one.
  commands_before_start = join("\n",
  slice(local.run_command, 0, length(local.run_command) - 1))
}

resource "aws_ssm_document" "deploy" {
  name            = local.document_name
  document_type   = "Command"
  document_format = "JSON"
  content         = local.document

  lifecycle {
    precondition {
      condition     = var.inputs_revision == 0
      error_message = "The pack ${var.name} has inputs, such as a licence, and the step that brings them to its host is not built yet (docs/PACKS.md E.16, step 7). Remove the settings CLANKER_PACK_<NAME>_* of the pack, or wait for that step."
    }
    precondition {
      condition     = alltrue([for item in local.runtimes : item.kind == "deb"])
      error_message = "The release ${var.release} of ${var.name} has a runtime of the kind uv-python, which the steps on a host do not install yet."
    }
    precondition {
      condition = alltrue([
        for executables in values(local.runtime_executables) : length(distinct(executables)) == 1
      ])
      error_message = "Each runtime of the release ${var.release} of ${var.name} must have one executable for all architectures."
    }
    precondition {
      condition = length(local.unknown_names) == 0 && alltrue([
        for text in local.file_texts : !strcontains(text, local.cut)
      ])
      error_message = "A configuration file of ${var.name} has a placeholder without a value (${join(", ", local.unknown_names)}) or the character U+0001."
    }
    precondition {
      condition = (
        !strcontains(local.commands_before_start, "{{") &&
        !contains(split("\n", local.script), "CLANKER_SCRIPT")
      )
      error_message = "The commands of the deploy document of ${var.name} have {{, which Run Command reads as a parameter, or the end mark of the script."
    }
    precondition {
      condition     = length(local.document) <= 64000
      error_message = "The deploy document of ${var.name} has ${length(local.document)} characters; Systems Manager takes 64 KB. Make the configuration files of the pack smaller."
    }
  }
}

# The step install. It runs again when the document changes: a new release, new files of
# the pack, or a new script of the core. The plan of the core maps the steps by this
# address.
resource "terraform_data" "host_step" {
  for_each = toset(["install"])

  input            = var.release
  triggers_replace = { document = sha256(aws_ssm_document.deploy.content) }

  provisioner "local-exec" {
    interpreter = [
      var.clanker_command, "host", "run", "--region", var.region, "--env", var.env_name,
      "--pack", var.name, "--document-version", aws_ssm_document.deploy.latest_version,
      "--timeout", tostring(var.deploy.timeout_seconds), "--step",
    ]
    command = each.key
  }
}
