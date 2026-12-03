# The module of the steps of a host pack (docs/PACKS.md E.5 and E.6), with the test pack in
# tests/fixtures/ledger. Each run is a plan: no step runs, and no run calls AWS.

mock_provider "aws" {}

variables {
  env_name = "test-env"
  region   = "us-east-1"
  name     = "ledger"
  release  = "4.2.1"
  pack_dir = "tests/fixtures/ledger"
  database = { host = "db.example.internal", port = 5432, sslmode = "require" }
  deploy = {
    port                       = 3939
    data_path                  = "/var/lib/ledger"
    units                      = ["ledger.service"]
    ping_path                  = "/__ping__"
    primary_path               = "/settings"
    install_environment        = {}
    inputs                     = []
    files                      = [{ source = "host/ledger.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
    after_start                = "host/after-start.sh"
    database_password_variable = "LEDGER_DATABASE_PASSWORD"
    timeout_seconds            = 1800
  }
  clanker_command = "/usr/local/bin/clanker"
}

run "the_document_holds_the_step_install" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  assert {
    condition = (
      aws_ssm_document.deploy.name == "clanker-test-env-deploy-ledger" &&
      aws_ssm_document.deploy.document_type == "Command"
    )
    error_message = "The deploy document must be the Command document clanker-<env>-deploy-<pack>."
  }

  assert {
    condition = (
      jsondecode(aws_ssm_document.deploy.content).parameters.step.allowedValues == ["install", "licence"] &&
      jsondecode(aws_ssm_document.deploy.content).parameters.volume.allowedPattern == "^vol-[0-9a-f]{8,17}$"
    )
    error_message = "The parameters must allow the steps install and licence and the ID of a volume only."
  }

  assert {
    condition     = jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.timeoutSeconds == "1800"
    error_message = "The step must have the time limit of the manifest."
  }

  assert {
    condition = endswith(
      jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand[length(jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand) - 1],
      "deploy.sh '{{ step }}' '{{ volume }}' /var/lib/clanker/ledger/plan",
    )
    error_message = "The last command must start the script with the step and the volume."
  }

  assert {
    condition = length(setsubtract([
      "pack ledger", "version 4.2.1", "data /var/lib/ledger", "port 3939", "ping /__ping__",
      "primary /settings", "region us-east-1", "unit ledger.service",
      "password LEDGER_DATABASE_PASSWORD /clanker-host/test-env/ledger/database-password",
      "package ledger arm64 https://packages.example.com/pool/ledger_4.2.1_arm64.deb 1111111111111111111111111111111111111111111111111111111111111111",
      "package ledger amd64 https://packages.example.com/pool/ledger_4.2.1_amd64.deb 2222222222222222222222222222222222222222222222222222222222222222",
      "runtime r arm64 https://packages.example.com/pool/r-4.6.2_1_arm64.deb 3333333333333333333333333333333333333333333333333333333333333333",
      "after_start ${filebase64("tests/fixtures/ledger/host/after-start.sh")}",
    ], jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand)) == 0
    error_message = "The plan must have the pack, the release, the host fields, the packages and runtimes of both architectures, and the hook."
  }

  assert {
    condition = base64decode(split(" ", one([
      for line in jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand :
      line if startswith(line, "file /etc/ledger/ledger.conf 0600 ")
      ]))[3]) == join("\n", [
      "[Server]", "Address = \"\"", "DataDir = /var/lib/ledger", "", "[Postgres]",
      "URL = \"postgres://ledger@db.example.internal:5432/ledger?sslmode=require\"", "",
      "[R]", "Executable = /opt/R/4.6.2/bin/R",
      "# A mail address such as ops@@example stays as it is.", "",
    ])
    error_message = "The configuration file must have each placeholder replaced, also two side by side, and keep any other @@."
  }

  assert {
    condition = (
      terraform_data.host_step["install"].input == "4.2.1" &&
      length(terraform_data.host_step) == 1 &&
      length(terraform_data.licence) == 0
    )
    error_message = "Without a revision of the inputs the layer must run the step install, and only it, for the release."
  }

  assert {
    condition = length([
      for line in jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand :
      line if startswith(line, "input ") || startswith(line, "install_env ")
    ]) == 0
    error_message = "A pack with no inputs and no install variables must have no such line in its plan."
  }
}

# A licence that a person gives after the install: the core writes the inputs into their
# parameters and gives their revision. The plan of the step licence names each parameter,
# and the step runs after the step install.
run "a_revision_of_the_inputs_runs_the_step_licence" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    inputs_revision = 7
    deploy = {
      port                = 3939
      data_path           = "/var/lib/ledger"
      units               = ["ledger.service"]
      ping_path           = "/__ping__"
      primary_path        = "/settings"
      install_environment = { RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION = "1" }
      inputs = [
        { key = "license-key", kind = "text" },
        { key = "license-file", kind = "file" },
        { key = "admin-password", kind = "generated" },
      ]
      files                      = [{ source = "host/ledger.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
      after_start                = "host/after-start.sh"
      database_password_variable = "LEDGER_DATABASE_PASSWORD"
      timeout_seconds            = 1800
    }
  }

  assert {
    condition = length(setsubtract([
      "install_env RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION 1",
      "input text license-key /clanker-host/test-env/ledger/inputs/license-key",
      "input file license-file /clanker-host/test-env/ledger/inputs/license-file",
      "input generated admin-password /clanker-host/test-env/ledger/inputs/admin-password",
    ], jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand)) == 0
    error_message = "The plan must have the install variable and the parameter of each input."
  }

  assert {
    condition = (
      length(terraform_data.licence) == 1 &&
      terraform_data.licence[0].input == 7 &&
      terraform_data.licence[0].triggers_replace == { revision = 7 } &&
      length(terraform_data.host_step) == 1
    )
    error_message = "A revision of the inputs must run the step licence once, again only for a new revision."
  }
}

run "a_revision_without_inputs_is_refused" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    inputs_revision = 7
  }

  expect_failures = [aws_ssm_document.deploy]
}

run "two_licence_keys_are_refused" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    deploy = {
      port                       = 3939
      data_path                  = "/var/lib/ledger"
      units                      = ["ledger.service"]
      ping_path                  = "/__ping__"
      primary_path               = "/settings"
      install_environment        = {}
      inputs                     = [{ key = "a-key", kind = "text" }, { key = "b-key", kind = "text" }]
      files                      = [{ source = "host/ledger.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
      after_start                = ""
      database_password_variable = ""
      timeout_seconds            = 1800
    }
  }

  expect_failures = [var.deploy]
}

# A value with a space would break the line of the plan of deploy.sh.
run "an_install_variable_with_a_space_is_refused" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    deploy = {
      port                       = 3939
      data_path                  = "/var/lib/ledger"
      units                      = ["ledger.service"]
      ping_path                  = "/__ping__"
      primary_path               = "/settings"
      install_environment        = { DEBIAN_FRONTEND = "noninteractive x" }
      inputs                     = []
      files                      = [{ source = "host/ledger.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
      after_start                = ""
      database_password_variable = ""
      timeout_seconds            = 1800
    }
  }

  expect_failures = [var.deploy]
}

run "a_placeholder_without_a_value_is_refused" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    deploy = {
      port                       = 3939
      data_path                  = "/var/lib/ledger"
      units                      = ["ledger.service"]
      ping_path                  = "/__ping__"
      primary_path               = "/settings"
      install_environment        = {}
      inputs                     = []
      files                      = [{ source = "host/unknown.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
      after_start                = ""
      database_password_variable = ""
      timeout_seconds            = 1800
    }
  }

  expect_failures = [aws_ssm_document.deploy]
}

run "a_python_runtime_is_refused" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    release = "4.2.2"
    deploy = {
      port                       = 3939
      data_path                  = "/var/lib/ledger"
      units                      = ["ledger.service"]
      ping_path                  = "/__ping__"
      primary_path               = "/settings"
      install_environment        = {}
      inputs                     = []
      files                      = [{ source = "host/plain.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
      after_start                = ""
      database_password_variable = ""
      timeout_seconds            = 1800
    }
  }

  expect_failures = [aws_ssm_document.deploy]
}

run "a_short_time_limit_is_refused" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    deploy = {
      port                       = 3939
      data_path                  = "/var/lib/ledger"
      units                      = ["ledger.service"]
      ping_path                  = "/__ping__"
      primary_path               = "/settings"
      install_environment        = {}
      inputs                     = []
      files                      = [{ source = "host/ledger.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
      after_start                = ""
      database_password_variable = ""
      timeout_seconds            = 5
    }
  }

  expect_failures = [var.deploy]
}

# The pack connect-vm of packs/ with the module: its release record and its configuration
# file give a document with every placeholder filled.
run "the_pack_connect_vm_gives_a_document" {
  command = plan

  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    name     = "connect-vm"
    release  = "2026.11.1"
    pack_dir = "../../../../packs/connect-vm"
    deploy = {
      port                       = 3939
      data_path                  = "/var/lib/connect"
      units                      = ["connect.service"]
      ping_path                  = "/__ping__"
      primary_path               = "/settings"
      install_environment        = {}
      inputs                     = []
      files                      = [{ source = "host/connect.gcfg", path = "/etc/connect/connect.gcfg", mode = "0600" }]
      after_start                = "host/after-start.sh"
      database_password_variable = "CONNECT_POSTGRES_PASSWORD"
      timeout_seconds            = 1800
    }
  }

  assert {
    condition = length([
      for line in jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand :
      line if startswith(line, "package ") || startswith(line, "runtime ")
    ]) == 6
    error_message = "The document must have the package and the two runtimes for both architectures."
  }

  assert {
    condition = length(setsubtract([
      "URL = \"postgres://connect-vm@db.example.internal:5432/connect-vm?sslmode=require\"",
      "Executable = \"/opt/R/4.6.2/bin/R\"", "Executable = \"/opt/quarto/bin/quarto\"",
      "Address = \"\"", "DataDir = \"/var/lib/connect\"",
      ], split("\n", base64decode(split(" ", one([
        for line in jsondecode(aws_ssm_document.deploy.content).mainSteps[0].inputs.runCommand :
        line if startswith(line, "file /etc/connect/connect.gcfg 0600 ")
    ]))[3])))) == 0
    error_message = "The configuration file of Connect must have the database, the runtimes, the empty address and the data path."
  }
}
