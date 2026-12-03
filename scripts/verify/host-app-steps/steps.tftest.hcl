# The applies of the steps of a host pack in 50-app on AWS, with mock providers and the
# stand-in of `clanker host run` (stand-in/clanker), in the order that a live installation
# of connect-vm meets them (docs/PACKS.md E.12): its first install from before the step
# licence, the update of the platform code, then a licence that a person gives later and a
# new licence. host-app-steps-check.sh reads the steps that ran from the log of the stand-in.
# Each run applies, so the provisioners run; that is why this file is not in tests/ of the
# layer. All names are fakes.

mock_provider "aws" {}

variables {
  env_name = "test-env"
  region   = "us-east-1"
  name     = "ledger"
  release  = "4.2.1"
  pack_dir = "tests/fixtures/ledger"
  database = { host = "db.example.internal", port = 5432, sslmode = "require" }
  # The fields of this release: the inputs and the install variable.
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

# The install of the first live run: no input and no install variable in the plan.
run "the_first_install" {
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
      after_start                = "host/after-start.sh"
      database_password_variable = "LEDGER_DATABASE_PASSWORD"
      timeout_seconds            = 1800
    }
  }

  assert {
    condition     = length(terraform_data.licence) == 0
    error_message = "Without a revision of the inputs no step licence runs."
  }
}

# The update of the platform code brings the plan with the inputs and the install variable:
# a new document, so the step install runs again on the same machine, and still no licence.
run "the_update_of_the_platform_code" {
  module {
    source = "../../../modules/aws/host-app"
  }

  assert {
    condition     = length(terraform_data.licence) == 0
    error_message = "The update of the platform code runs no step licence while no licence was given."
  }
}

# A licence that a person gives later: only the step licence runs.
run "a_licence_given_later" {
  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    inputs_revision = 7
  }

  assert {
    condition     = length(terraform_data.licence) == 1 && terraform_data.licence[0].output == 7
    error_message = "A revision of the inputs must run the step licence."
  }
}

# The same revision again runs nothing.
run "the_same_licence_again" {
  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    inputs_revision = 7
  }
}

# A new licence, such as the one that a person buys after a trial, runs the step licence
# again, and the step install not.
run "a_new_licence" {
  module {
    source = "../../../modules/aws/host-app"
  }

  variables {
    inputs_revision = 8
  }
}
