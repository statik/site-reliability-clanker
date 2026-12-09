# The home stack on Google Cloud with mock providers: no project is used. The labels that
# the provider adds by default_labels are checked in labels.tftest.hcl with the real
# provider, because a mock provider does not compute them.

mock_provider "google" {
  mock_data "google_compute_subnetwork" {
    defaults = {
      network                  = "https://www.googleapis.com/compute/v1/projects/test-project/global/networks/net"
      private_ip_google_access = true
      self_link                = "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-central1/subnetworks/apps"
    }
  }

  mock_data "google_compute_zones" {
    defaults = { names = ["us-central1-c", "us-central1-a", "us-central1-b"] }
  }

  mock_resource "google_sql_database_instance" {
    defaults = {
      psc_service_attachment_link = "projects/tenant-1/regions/us-central1/serviceAttachments/a-1"
    }
  }

  mock_resource "google_certificate_manager_dns_authorization" {
    defaults = {
      dns_resource_record = [{
        name = "_acme-challenge_abc.src-test.gcp.example.com."
        type = "CNAME"
        data = "abc.1.authorize.certificatemanager.goog."
      }]
    }
  }

  mock_resource "google_certificate_manager_certificate" {
    defaults = { id = "projects/test-project/locations/us-central1/certificates/clanker-test-core" }
  }

  mock_resource "google_dns_managed_zone" {
    defaults = {
      name_servers = ["ns-cloud-a1.googledomains.com.", "ns-cloud-a2.googledomains.com.",
      "ns-cloud-a3.googledomains.com.", "ns-cloud-a4.googledomains.com."]
    }
  }

  mock_resource "google_secret_manager_secret_version" {
    defaults = { version = "1" }
  }
}

mock_provider "random" {}

mock_provider "tls" {}

# The Ed25519 key of test 1 in RFC 8032, so that the signing key has a known value.
override_resource {
  target = tls_private_key.signing
  values = {
    private_key_pem_pkcs8 = <<-EOT
      -----BEGIN PRIVATE KEY-----
      MC4CAQAwBQYDK2VwBCIEIJ1hsZ3v/VpguoRK9JLsLMREScVpezJpGXA7rAMcrn9g
      -----END PRIVATE KEY-----
    EOT
    public_key_pem        = <<-EOT
      -----BEGIN PUBLIC KEY-----
      MCowBQYDK2VwAyEA11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo=
      -----END PUBLIC KEY-----
    EOT
  }
}

override_resource {
  target = google_service_account.core
  values = {
    email  = "clanker-test-core@test-project.iam.gserviceaccount.com"
    member = "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
  }
}

override_resource {
  target = google_service_account.keycloak
  values = {
    email  = "clanker-test-core-idp@test-project.iam.gserviceaccount.com"
    member = "serviceAccount:clanker-test-core-idp@test-project.iam.gserviceaccount.com"
  }
}

# A mock provider can give the two custom roles the same random name.
override_resource {
  target = google_project_iam_custom_role.core_settings
  values = { name = "projects/test-project/roles/clanker_test_core_settings" }
}

override_resource {
  target = google_compute_address.load_balancer
  values = { address = "10.20.0.5", id = "projects/test-project/regions/us-central1/addresses/clanker-test-core-lb" }
}

override_resource {
  target = google_compute_address.database
  values = { address = "10.20.0.6", id = "projects/test-project/regions/us-central1/addresses/clanker-test-core-db" }
}

override_resource {
  target = random_password.database
  values = { result = "databasepassword" }
}

variables {
  env_name           = "test"
  project_id         = "test-project"
  region             = "us-central1"
  network            = "projects/test-project/global/networks/net"
  subnet             = "projects/test-project/regions/us-central1/subnetworks/apps"
  proxy_subnet_range = "10.129.0.0/23"
  dns_domain         = "gcp.example.com"
  keycloak_realm     = file("../keycloak-realm.json")
}

run "nothing_has_an_external_address" {
  command = apply

  assert {
    condition = (
      !google_sql_database_instance.core.settings[0].ip_configuration[0].ipv4_enabled &&
      length(google_sql_database_instance.core.settings[0].ip_configuration[0].authorized_networks) == 0 &&
      google_sql_database_instance.core.settings[0].ip_configuration[0].private_network == null
    )
    error_message = "The database must have no public address and no address by private services access."
  }

  assert {
    condition = alltrue([
      google_compute_address.load_balancer.address_type == "INTERNAL",
      google_compute_address.database.address_type == "INTERNAL",
    ])
    error_message = "Each address of the home must be internal."
  }

  assert {
    condition = (
      google_compute_forwarding_rule.https.load_balancing_scheme == "INTERNAL_MANAGED" &&
      google_compute_forwarding_rule.https.ip_address == google_compute_address.load_balancer.id &&
      google_compute_forwarding_rule.https.port_range == "443"
    )
    error_message = "The load balancer must be a regional internal Application Load Balancer on the internal address and port 443."
  }

  assert {
    condition = (
      length(google_compute_instance.keycloak.network_interface) == 1 &&
      length(google_compute_instance.keycloak.network_interface[0].access_config) == 0 &&
      length(google_compute_instance.keycloak.network_interface[0].ipv6_access_config) == 0
    )
    error_message = "The VM of Keycloak must have no external address."
  }
}

run "the_vm_of_keycloak_is_a_shielded_vm_with_os_login_and_its_own_account" {
  command = apply

  assert {
    condition = (
      google_compute_instance.keycloak.shielded_instance_config[0].enable_secure_boot &&
      google_compute_instance.keycloak.shielded_instance_config[0].enable_vtpm &&
      google_compute_instance.keycloak.shielded_instance_config[0].enable_integrity_monitoring
    )
    error_message = "The VM of Keycloak must be a Shielded VM."
  }

  assert {
    condition = (
      google_compute_instance.keycloak.metadata["enable-oslogin"] == "TRUE" &&
      google_compute_instance.keycloak.metadata["block-project-ssh-keys"] == "TRUE"
    )
    error_message = "The VM of Keycloak must use OS Login and no SSH key of the project."
  }

  assert {
    condition = (
      google_compute_instance.keycloak.metadata["google-logging-enabled"] == "true" &&
      google_project_iam_member.keycloak_writes_logs.role == "roles/logging.logWriter" &&
      google_project_iam_member.keycloak_writes_logs.member == "serviceAccount:clanker-test-core-idp@test-project.iam.gserviceaccount.com"
    )
    error_message = "The VM of Keycloak must ship the logs of its container to Cloud Logging, as its own account with roles/logging.logWriter."
  }

  assert {
    condition = (
      google_compute_instance.keycloak.service_account[0].email == "clanker-test-core-idp@test-project.iam.gserviceaccount.com" &&
      google_compute_instance.keycloak.machine_type == "e2-small" &&
      google_compute_instance.keycloak.zone == "us-central1-a" &&
      google_compute_instance.keycloak.boot_disk[0].initialize_params[0].image == "cos-cloud/cos-stable"
    )
    error_message = "Keycloak must run on an e2-small of Container-Optimized OS, in the first zone of the region, as its own account."
  }

  assert {
    condition = (
      google_compute_instance.keycloak.labels == tomap({ clanker_env = "test", clanker_layer = "home" }) &&
      google_compute_instance.keycloak.boot_disk[0].initialize_params[0].labels == tomap({ clanker_env = "test", clanker_layer = "home" }) &&
      google_compute_disk.keycloak_data.labels == tomap({ clanker_env = "test", clanker_layer = "home" })
    )
    error_message = "The VM, its boot disk and its data disk must carry the labels clanker_env and clanker_layer."
  }

  assert {
    condition = (
      google_compute_disk.keycloak_data.size == 10 &&
      google_compute_disk.keycloak_data.zone == google_compute_instance.keycloak.zone &&
      google_compute_instance.keycloak.attached_disk[0].device_name == "keycloak-data" &&
      google_compute_instance.keycloak.metadata["keycloak-data-device"] == "keycloak-data"
    )
    error_message = "The file database must be on a persistent disk of 10 GB that the VM attaches as keycloak-data."
  }
}

run "the_database_is_reached_through_private_service_connect" {
  command = apply

  assert {
    condition = (
      google_sql_database_instance.core.settings[0].ip_configuration[0].psc_config[0].psc_enabled &&
      tolist(google_sql_database_instance.core.settings[0].ip_configuration[0].psc_config[0].allowed_consumer_projects) == tolist(["test-project"])
    )
    error_message = "The database must accept the Private Service Connect endpoint of this project only."
  }

  assert {
    condition = (
      google_compute_forwarding_rule.database.target == "projects/tenant-1/regions/us-central1/serviceAttachments/a-1" &&
      google_compute_forwarding_rule.database.load_balancing_scheme == "" &&
      google_compute_forwarding_rule.database.ip_address == google_compute_address.database.id &&
      google_compute_address.database.subnetwork == "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-central1/subnetworks/apps"
    )
    error_message = "The endpoint must be an address of the subnet and a forwarding rule to the service attachment of the database."
  }

  assert {
    condition     = google_sql_database_instance.core.settings[0].ip_configuration[0].ssl_mode == "ENCRYPTED_ONLY"
    error_message = "The database must refuse a connection without TLS."
  }

  assert {
    condition = nonsensitive(google_secret_manager_secret_version.core["CLANKER_DATABASE_URL"].secret_data) == join("", [
      "postgres://clanker:databasepassword@10.20.0.6:5432/clanker?sslmode=require&",
      "options=-c%20statement_timeout%3D5min",
    ])
    error_message = "CLANKER_DATABASE_URL must name the endpoint, require TLS and set the statement timeout."
  }
}

run "the_database_keeps_its_backups_and_refuses_a_delete" {
  command = plan

  assert {
    condition = (
      google_sql_database_instance.core.database_version == "POSTGRES_18" &&
      google_sql_database_instance.core.settings[0].edition == "ENTERPRISE" &&
      google_sql_database_instance.core.settings[0].tier == "db-g1-small" &&
      google_sql_database_instance.core.settings[0].availability_type == "ZONAL"
    )
    error_message = "The database of a test environment is PostgreSQL 18 of the edition ENTERPRISE on db-g1-small in one zone."
  }

  assert {
    condition = (
      google_sql_database_instance.core.deletion_protection &&
      google_sql_database_instance.core.settings[0].deletion_protection_enabled
    )
    error_message = "OpenTofu and Cloud SQL must both refuse to delete the database."
  }

  assert {
    condition = (
      google_sql_database_instance.core.settings[0].backup_configuration[0].enabled &&
      google_sql_database_instance.core.settings[0].backup_configuration[0].point_in_time_recovery_enabled &&
      google_sql_database_instance.core.settings[0].backup_configuration[0].transaction_log_retention_days == 7 &&
      google_sql_database_instance.core.settings[0].backup_configuration[0].backup_retention_settings[0].retained_backups == 7
    )
    error_message = "The database must keep 7 daily backups and 7 days of the log for point-in-time recovery."
  }

  assert {
    condition = (
      google_sql_database_instance.core.settings[0].final_backup_config[0].enabled &&
      google_sql_database_instance.core.settings[0].final_backup_config[0].retention_days == 30
    )
    error_message = "Cloud SQL must take a final backup when it deletes the database and keep it for 30 days."
  }

  assert {
    condition = (
      google_sql_database.core.deletion_policy == "ABANDON" &&
      google_sql_user.core.deletion_policy == "ABANDON"
    )
    error_message = "The destroy must leave the database and the user to the deletion of the instance, which owns their tables."
  }

  assert {
    condition = {
      for flag in google_sql_database_instance.core.settings[0].database_flags : flag.name => flag.value
      } == {
      tcp_keepalives_idle                 = "30"
      tcp_keepalives_interval             = "10"
      tcp_keepalives_count                = "3"
      idle_in_transaction_session_timeout = "60000"
      log_lock_waits                      = "on"
    }
    error_message = "The database must end the sessions of a core that stopped within a minute (#293)."
  }

  assert {
    condition     = google_sql_database_instance.core.settings[0].user_labels == tomap({ clanker_env = "test", clanker_layer = "home" })
    error_message = "The provider gives Cloud SQL no default labels, so the instance must carry them as user_labels."
  }
}

run "the_removal_turns_off_the_protection_and_can_skip_the_final_backup" {
  command = plan

  variables {
    database_deletion_protection = false
    database_final_backup        = false
  }

  assert {
    condition = (
      !google_sql_database_instance.core.deletion_protection &&
      !google_sql_database_instance.core.settings[0].deletion_protection_enabled &&
      !google_sql_database_instance.core.settings[0].final_backup_config[0].enabled
    )
    error_message = "The removal must be able to turn off both protections and the final backup."
  }
}

run "a_production_database_is_db_custom_1_3840_with_longer_backups" {
  command = plan

  variables {
    database_tier        = "db-custom-1-3840"
    database_backup_days = 30
  }

  assert {
    condition = (
      google_sql_database_instance.core.settings[0].tier == "db-custom-1-3840" &&
      google_sql_database_instance.core.settings[0].backup_configuration[0].backup_retention_settings[0].retained_backups == 30
    )
    error_message = "The inputs must set the machine type and the backups."
  }
}

run "the_database_has_one_of_the_two_offered_tiers" {
  command = plan

  variables {
    database_tier = "db-f1-micro"
  }

  expect_failures = [var.database_tier]
}

run "the_backups_last_a_week_or_more" {
  command = plan

  variables {
    database_backup_days = 3
  }

  expect_failures = [var.database_backup_days]
}

run "the_firewall_admits_only_iap_and_the_load_balancer" {
  command = apply

  assert {
    condition = (
      google_compute_firewall.relay.direction == "INGRESS" &&
      tolist(google_compute_firewall.relay.source_ranges) == tolist(["35.235.240.0/20"]) &&
      tolist(google_compute_firewall.relay.target_service_accounts) == tolist(["clanker-test-core@test-project.iam.gserviceaccount.com"]) &&
      length(google_compute_firewall.relay.allow) == 1 &&
      one(google_compute_firewall.relay.allow).protocol == "tcp" &&
      tolist(one(google_compute_firewall.relay.allow).ports) == tolist(["8443"]) &&
      google_compute_firewall.relay.source_tags == null
    )
    error_message = "Only IAP TCP forwarding (35.235.240.0/20) may reach the relay port 8443, of the core's service account only."
  }

  assert {
    condition = (
      toset(google_compute_firewall.load_balancer.source_ranges) == toset(["35.191.0.0/16", "130.211.0.0/22", "10.129.0.0/23"]) &&
      tolist(google_compute_firewall.load_balancer.target_service_accounts) == tolist(["clanker-test-core@test-project.iam.gserviceaccount.com"]) &&
      tolist(one(google_compute_firewall.load_balancer.allow).ports) == tolist(["7070"])
    )
    error_message = "Only the health checks and the proxy-only subnet may reach the port of the core."
  }

  assert {
    condition = (
      toset(google_compute_firewall.keycloak.source_ranges) == toset(["35.191.0.0/16", "130.211.0.0/22", "10.129.0.0/23"]) &&
      tolist(google_compute_firewall.keycloak.target_service_accounts) == tolist(["clanker-test-core-idp@test-project.iam.gserviceaccount.com"]) &&
      tolist(one(google_compute_firewall.keycloak.allow).ports) == tolist(["8080"])
    )
    error_message = "Only the health checks and the proxy-only subnet may reach the port of Keycloak, of its service account only."
  }

  assert {
    condition = alltrue([
      for rule in [google_compute_firewall.relay, google_compute_firewall.load_balancer, google_compute_firewall.keycloak] :
      !contains(rule.source_ranges, "0.0.0.0/0") && alltrue([
        for allow in rule.allow : !contains(allow.ports, "22")
      ])
    ])
    error_message = "No firewall rule of the home may admit every address or SSH."
  }
}

run "the_stack_makes_the_proxy_only_subnet_and_the_nat" {
  command = apply

  assert {
    condition = (
      length(google_compute_subnetwork.proxy) == 1 &&
      google_compute_subnetwork.proxy[0].purpose == "REGIONAL_MANAGED_PROXY" &&
      google_compute_subnetwork.proxy[0].role == "ACTIVE" &&
      google_compute_subnetwork.proxy[0].ip_cidr_range == "10.129.0.0/23" &&
      google_compute_subnetwork.proxy[0].network == "projects/test-project/global/networks/net"
    )
    error_message = "Without proxy_subnet_exists the stack must make the active proxy-only subnet."
  }

  assert {
    condition = (
      length(google_compute_router_nat.this) == 1 &&
      google_compute_router_nat.this[0].nat_ip_allocate_option == "AUTO_ONLY" &&
      google_compute_router_nat.this[0].source_subnetwork_ip_ranges_to_nat == "LIST_OF_SUBNETWORKS" &&
      [for subnet in google_compute_router_nat.this[0].subnetwork : subnet.name] == [
        "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-central1/subnetworks/apps",
      ]
    )
    error_message = "Without nat_exists the stack must make Cloud NAT for the subnet only."
  }
}

run "the_stack_uses_a_proxy_only_subnet_and_a_nat_that_exist" {
  command = plan

  variables {
    proxy_subnet_exists = true
    nat_exists          = true
  }

  assert {
    condition = (
      length(google_compute_subnetwork.proxy) == 0 &&
      length(google_compute_router.this) == 0 &&
      length(google_compute_router_nat.this) == 0 &&
      contains(google_compute_firewall.load_balancer.source_ranges, "10.129.0.0/23")
    )
    error_message = "With proxy_subnet_exists and nat_exists the stack must make neither, and admit the existing proxy-only subnet."
  }
}

run "the_proxy_only_subnet_has_64_addresses_or_more" {
  command = plan

  variables {
    proxy_subnet_range = "10.129.0.0/27"
  }

  expect_failures = [var.proxy_subnet_range]
}

run "the_names_have_a_managed_certificate_in_the_region" {
  command = apply

  assert {
    condition = alltrue([
      for key, host in { core = "src-test.gcp.example.com", idp = "src-test-idp.gcp.example.com" } :
      google_certificate_manager_dns_authorization.this[key].domain == host &&
      google_certificate_manager_dns_authorization.this[key].type == "PER_PROJECT_RECORD" &&
      google_certificate_manager_dns_authorization.this[key].location == "us-central1"
    ])
    error_message = "Each name must have a regional PER_PROJECT_RECORD DNS authorization."
  }

  assert {
    condition = (
      google_certificate_manager_certificate.this.location == "us-central1" &&
      google_certificate_manager_certificate.this.managed[0].domains == tolist(["src-test.gcp.example.com", "src-test-idp.gcp.example.com"]) &&
      length(google_certificate_manager_certificate.this.managed[0].dns_authorizations) == 2
    )
    error_message = "The certificate must be a regional managed certificate of the two names."
  }

  assert {
    condition = (
      tolist(google_compute_region_target_https_proxy.this.certificate_manager_certificates) == tolist([
        "projects/test-project/locations/us-central1/certificates/clanker-test-core",
      ]) &&
      google_compute_region_ssl_policy.this.min_tls_version == "TLS_1_2"
    )
    error_message = "The proxy must use the certificate and refuse TLS older than 1.2."
  }

  assert {
    condition = alltrue([
      for record in google_dns_record_set.authorization :
      record.type == "CNAME" && record.managed_zone == google_dns_managed_zone.this.name
    ])
    error_message = "The CNAME of each authorization must be in the zone."
  }

  assert {
    condition = (
      google_dns_managed_zone.this.dns_name == "gcp.example.com." &&
      google_dns_managed_zone.this.visibility == "public" &&
      google_dns_record_set.host["core"].name == "src-test.gcp.example.com." &&
      google_dns_record_set.host["idp"].name == "src-test-idp.gcp.example.com." &&
      alltrue([for record in google_dns_record_set.host : record.type == "A" && tolist(record.rrdatas) == tolist(["10.20.0.5"])])
    )
    error_message = "The two names must point to the internal address of the load balancer in the public zone of dns_domain."
  }

  assert {
    condition     = length(output.name_servers) == 4
    error_message = "The stack must give the name servers of the zone, for the delegation."
  }
}

run "the_load_balancer_sends_each_name_to_its_service" {
  command = apply

  assert {
    condition = (
      length(google_compute_region_url_map.this.host_rule) == 2 &&
      google_compute_region_url_map.this.default_url_redirect[0].host_redirect == "src-test.gcp.example.com"
    )
    error_message = "A request for another name must go to the dashboard."
  }

  assert {
    condition = anytrue([
      for matcher in google_compute_region_url_map.this.path_matcher :
      matcher.name == "idp" && anytrue([
        for rule in matcher.route_rules :
        rule.match_rules[0].full_path_match == "/" &&
        rule.url_redirect[0].host_redirect == "src-test.gcp.example.com" &&
        rule.url_redirect[0].redirect_response_code == "FOUND"
      ])
    ])
    error_message = "The root of the Keycloak name must redirect to the dashboard (#228)."
  }

  assert {
    condition = (
      google_compute_region_backend_service.core.load_balancing_scheme == "INTERNAL_MANAGED" &&
      length(google_compute_region_backend_service.core.backend) == 0 &&
      google_compute_region_health_check.core.http_health_check[0].request_path == "/livez" &&
      google_compute_region_health_check.core.http_health_check[0].port == 7070
    )
    error_message = "Phase 1 must give the core a backend service with no backend and a health check of /livez on 7070."
  }

  assert {
    condition = (
      google_compute_region_health_check.keycloak.http_health_check[0].request_path == "/realms/clanker/.well-known/openid-configuration" &&
      google_compute_region_health_check.keycloak.http_health_check[0].port == 8080 &&
      google_compute_region_backend_service.keycloak.protocol == "HTTP" &&
      google_compute_region_backend_service.keycloak.port_name == "keycloak" &&
      google_compute_region_backend_service.keycloak.load_balancing_scheme == "INTERNAL_MANAGED" &&
      length(google_compute_region_backend_service.keycloak.health_checks) == 1 &&
      length(google_compute_region_backend_service.keycloak.backend) == 1
    )
    error_message = "Keycloak must be a health-checked backend service of HTTP on the named port keycloak."
  }

  assert {
    condition = (
      google_compute_instance_group.keycloak.zone == google_compute_instance.keycloak.zone &&
      length(google_compute_instance_group.keycloak.instances) == 1 &&
      one(google_compute_instance_group.keycloak.named_port).name == "keycloak" &&
      one(google_compute_instance_group.keycloak.named_port).port == 8080
    )
    error_message = "The group of Keycloak must hold its VM and name the port 8080."
  }
}

run "keycloak_runs_the_digest_of_aws_in_a_container_of_the_vm" {
  command = apply

  assert {
    condition = (
      google_compute_instance.keycloak.metadata["keycloak-image"] ==
      "us-central1-docker.pkg.dev/test-project/clanker-test-core-quay/keycloak/keycloak@sha256:7e66a96e4739239070aeaf72e4c5decf0f7f682cfc725b9f7ea2b336eaba38b3" &&
      google_compute_instance.keycloak.metadata["keycloak-registry"] == "us-central1-docker.pkg.dev"
    )
    error_message = "Keycloak must run its digest through the remote repository of quay.io."
  }

  assert {
    condition = (
      google_artifact_registry_repository.quay.mode == "REMOTE_REPOSITORY" &&
      google_artifact_registry_repository.quay.remote_repository_config[0].docker_repository[0].custom_repository[0].uri == "https://quay.io" &&
      google_artifact_registry_repository_iam_member.keycloak_pulls.role == "roles/artifactregistry.reader" &&
      google_artifact_registry_repository_iam_member.keycloak_pulls.member == "serviceAccount:clanker-test-core-idp@test-project.iam.gserviceaccount.com"
    )
    error_message = "The remote repository must pull from quay.io, and only the account of Keycloak may read it."
  }

  assert {
    condition = (
      {
        for line in split("\n", google_compute_instance.keycloak.metadata["keycloak-environment"]) :
        split("=", line)[0] => substr(line, length(split("=", line)[0]) + 1, -1)
        } == {
        CLANKER_PUBLIC_URL   = "https://src-test.gcp.example.com"
        CLANKER_ADMIN_EMAIL  = "admin@src-test-idp.gcp.example.com"
        REALM_APPROVER_EMAIL = "approver@src-test-idp.gcp.example.com"
        KC_DB                = "dev-file"
        KC_HOSTNAME          = "https://src-test-idp.gcp.example.com"
        KC_HTTP_ENABLED      = "true"
        KC_PROXY_HEADERS     = "xforwarded"
        JAVA_OPTS_KC_HEAP    = "-XX:MaxRAMPercentage=50 -XX:MinRAMPercentage=50"
      } &&
      google_compute_instance.keycloak.metadata["keycloak-realm"] == file("../keycloak-realm.json") &&
      google_compute_instance.keycloak.metadata["keycloak-start"] == file("keycloak-start.sh")
    )
    error_message = "Keycloak must get the plain variables of AWS with the names of this stack, the realm and the entry point."
  }

  assert {
    condition = (
      {
        for line in split("\n", google_compute_instance.keycloak.metadata["keycloak-secrets"]) :
        split("=", line)[0] => split("=", line)[1]
        } == {
        CLANKER_OIDC_CLIENT_SECRET = "projects/test-project/secrets/clanker-test-core-idp-CLANKER_OIDC_CLIENT_SECRET/versions/1"
        REALM_ADMIN_PASSWORD       = "projects/test-project/secrets/clanker-test-core-idp-REALM_ADMIN_PASSWORD/versions/1"
        REALM_APPROVER_PASSWORD    = "projects/test-project/secrets/clanker-test-core-idp-REALM_APPROVER_PASSWORD/versions/1"
      }
    )
    error_message = "Keycloak must read its three secrets from Secret Manager, by version."
  }

  assert {
    condition = (
      google_compute_instance.keycloak.metadata["keycloak-realm-vars"] == "CLANKER_ADMIN_EMAIL CLANKER_OIDC_CLIENT_SECRET CLANKER_PUBLIC_URL REALM_ADMIN_PASSWORD REALM_APPROVER_EMAIL REALM_APPROVER_PASSWORD" &&
      !strcontains(google_compute_instance.keycloak.metadata["keycloak-environment"], "PASSWORD")
    )
    error_message = "The VM must check the variables of the realm, and its metadata must hold no secret value."
  }
}

run "a_missing_realm_variable_fails_the_plan" {
  command = plan

  variables {
    keycloak_realm = replace(file("../keycloak-realm.json"), "$${CLANKER_ADMIN_EMAIL}", "$${UNKNOWN_VARIABLE}")
  }

  expect_failures = [google_compute_instance.keycloak]
}

run "each_setting_is_a_secret_that_only_the_core_reads" {
  command = apply

  assert {
    condition = toset(keys(google_secret_manager_secret.core)) == toset([
      "CLANKER_DATABASE_URL", "CLANKER_SIGNING_KEY", "CLANKER_PUBLIC_URL", "CLANKER_OIDC_ISSUER",
      "CLANKER_OIDC_CLIENT_ID", "CLANKER_OIDC_CLIENT_SECRET", "CLANKER_ADMIN_EMAIL",
      "CLANKER_APPROVER_EMAILS", "CLANKER_RELAY_ADDR", "CLANKER_RELAY_TARGET",
      "CLANKER_LLM_PROVIDER", "CLANKER_LLM_PROJECT", "CLANKER_LLM_REGION",
    ])
    error_message = "Phase 1 must write these settings of the core, no CLANKER_T3_APPROVERS without t3_approvers and no model of a role without vertex_models."
  }

  assert {
    condition = alltrue([
      for name, secret in google_secret_manager_secret.core :
      secret.secret_id == "clanker-test-${name}" &&
      can(regex("^CLANKER_[A-Z0-9_]+$", name)) &&
      tolist([for replica in secret.replication[0].user_managed[0].replicas : replica.location]) == tolist(["us-central1"])
    ])
    error_message = "Each setting must be the secret clanker-<env>-<NAME> (internal/gcpsecrets), kept in the region."
  }

  assert {
    condition = alltrue([
      for name, binding in google_secret_manager_secret_iam_member.core :
      binding.secret_id == google_secret_manager_secret.core[name].id &&
      binding.role == "roles/secretmanager.secretAccessor" &&
      binding.member == "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
    ])
    error_message = "Each setting of the core must be readable by the core."
  }

  assert {
    condition = alltrue([
      for name, binding in google_secret_manager_secret_iam_member.idp :
      binding.secret_id == google_secret_manager_secret.idp[name].id &&
      binding.member == "serviceAccount:clanker-test-core-idp@test-project.iam.gserviceaccount.com"
    ])
    error_message = "Each setting of Keycloak must be readable by Keycloak."
  }

  assert {
    condition = alltrue([
      for secret in google_secret_manager_secret.idp :
      !can(regex("^clanker-test-[A-Z][A-Z0-9_]*$", secret.secret_id))
    ])
    error_message = "The core reads each secret clanker-<env>-<setting name>; a secret of Keycloak must not have such an ID."
  }

  assert {
    condition = (
      google_secret_manager_secret.bootstrap.secret_id == "clanker-test-CLANKER_GCP_BOOTSTRAP" &&
      tolist([for replica in google_secret_manager_secret.bootstrap.replication[0].user_managed[0].replicas : replica.location]) == tolist(["us-central1"]) &&
      !contains(keys(google_secret_manager_secret_version.core), "CLANKER_GCP_BOOTSTRAP") &&
      !contains(keys(google_secret_manager_secret.core), "CLANKER_GCP_BOOTSTRAP")
    )
    error_message = "Phase 1 must make the secret of CLANKER_GCP_BOOTSTRAP in the region with no version: the bootstrap of the layers adds it."
  }

  assert {
    condition = (
      google_secret_manager_secret_iam_member.bootstrap.secret_id == google_secret_manager_secret.bootstrap.id &&
      google_secret_manager_secret_iam_member.bootstrap.role == "roles/secretmanager.secretAccessor" &&
      google_secret_manager_secret_iam_member.bootstrap.member == "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
    )
    error_message = "The core must be the reader of the secret of CLANKER_GCP_BOOTSTRAP."
  }

  assert {
    condition = (
      google_project_iam_member.core_lists_secrets.role == "roles/secretmanager.viewer" &&
      google_project_iam_member.core_lists_secrets.member == "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
    )
    error_message = "The core must be able to list the secrets of the project, which shows no value."
  }
}

# The core writes three settings itself (internal/ownsettings): the Slack app that an admin
# connects on the dashboard. It may add, list and destroy the versions of those three
# secrets, and of no other secret.
run "the_core_writes_only_its_own_settings" {
  command = apply

  assert {
    condition = toset(keys(google_secret_manager_secret.written)) == toset([
      "CLANKER_SLACK_APP_TOKEN", "CLANKER_SLACK_BOT_TOKEN", "CLANKER_SLACK_CHANNEL",
      ]) && alltrue([
      for name, secret in google_secret_manager_secret.written :
      secret.secret_id == "clanker-test-${name}" &&
      tolist([for replica in secret.replication[0].user_managed[0].replicas : replica.location]) == tolist(["us-central1"])
    ])
    error_message = "The stack must make the secret clanker-<env>-<NAME> of each setting of Slack, kept in the region."
  }

  assert {
    condition = length(setintersection(
      toset(keys(google_secret_manager_secret.written)),
      toset(concat(keys(google_secret_manager_secret.core), keys(google_secret_manager_secret_version.core))),
    )) == 0
    error_message = "The secret of a setting that the core writes itself must have no version in the stack."
  }

  assert {
    condition = (
      google_project_iam_custom_role.core_settings.role_id == "clanker_test_core_settings" &&
      toset(google_project_iam_custom_role.core_settings.permissions) == toset([
        "secretmanager.versions.add", "secretmanager.versions.destroy", "secretmanager.versions.list",
      ])
    )
    error_message = "The role of the settings must hold only the add, the list and the destroy of versions."
  }

  assert {
    condition = alltrue(flatten([
      for bindings in [
        google_secret_manager_secret_iam_member.written_read,
        google_secret_manager_secret_iam_member.written_write,
        ] : [
        toset(keys(bindings)) == toset(keys(google_secret_manager_secret.written)),
        alltrue([
          for name, binding in bindings :
          binding.secret_id == google_secret_manager_secret.written[name].id &&
          binding.member == "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
        ]),
      ]
    ]))
    error_message = "Each of the three secrets must have one binding to read and one to write, for the core."
  }

  assert {
    condition = (
      toset([for binding in google_secret_manager_secret_iam_member.written_read : binding.role]) ==
      toset(["roles/secretmanager.secretAccessor"]) &&
      toset([for binding in google_secret_manager_secret_iam_member.written_write : binding.role]) ==
      toset([google_project_iam_custom_role.core_settings.name])
    )
    error_message = "The core must read the three secrets and write their versions with the role of the settings."
  }

  assert {
    condition = !anytrue(concat(
      [for binding in google_secret_manager_secret_iam_member.core : binding.role == google_project_iam_custom_role.core_settings.name],
      [for binding in google_secret_manager_secret_iam_member.idp : binding.role == google_project_iam_custom_role.core_settings.name],
      [google_secret_manager_secret_iam_member.bootstrap.role == google_project_iam_custom_role.core_settings.name],
      [for binding in [google_project_iam_member.core_lists_secrets, google_project_iam_member.core_calls_model,
      google_project_iam_member.keycloak_writes_logs] : binding.role == google_project_iam_custom_role.core_settings.name],
    ))
    error_message = "The role of the settings must be on the three secrets only, never on the project or another secret."
  }
}

run "the_settings_name_the_load_balancer_the_issuer_and_the_relay" {
  command = apply

  assert {
    condition = alltrue([
      for name, value in {
        CLANKER_PUBLIC_URL      = "https://src-test.gcp.example.com"
        CLANKER_OIDC_ISSUER     = "https://src-test-idp.gcp.example.com/realms/clanker"
        CLANKER_OIDC_CLIENT_ID  = "clanker"
        CLANKER_ADMIN_EMAIL     = "admin@src-test-idp.gcp.example.com"
        CLANKER_APPROVER_EMAILS = "approver@src-test-idp.gcp.example.com"
        CLANKER_RELAY_ADDR      = "0.0.0.0:8443"
        CLANKER_RELAY_TARGET    = "10.20.0.5:443"
      } : nonsensitive(google_secret_manager_secret_version.core[name].secret_data) == value
    ])
    error_message = "The settings must name the dashboard, the issuer, the users and the relay to the load balancer."
  }

  assert {
    condition = (
      nonsensitive(google_secret_manager_secret_version.core["CLANKER_SIGNING_KEY"].secret_data) ==
      "nWGxne/9WmC6hEr0kuwsxERJxWl7MmkZcDusAxyuf2DXWpgBgrEKt9VL/tPJZAc6DuFy89qmIyWvAhpo9wdRGg=="
    )
    error_message = "The signing key must be the seed and the public key of the Ed25519 key in base64."
  }

  assert {
    condition     = output.core_url == "https://src-test.gcp.example.com" && output.load_balancer_address == "10.20.0.5"
    error_message = "The outputs must give the dashboard and the address of the load balancer."
  }
}

run "the_number_of_t3_approvers_becomes_a_setting_of_the_core" {
  command = apply

  variables {
    t3_approvers = 1
  }

  assert {
    condition     = nonsensitive(google_secret_manager_secret_version.core["CLANKER_T3_APPROVERS"].secret_data) == "1"
    error_message = "t3_approvers must become CLANKER_T3_APPROVERS."
  }
}

run "the_core_calls_gemini_on_vertex_ai_in_its_project" {
  command = apply

  assert {
    condition = alltrue([
      for name, value in {
        CLANKER_LLM_PROVIDER = "vertex"
        CLANKER_LLM_PROJECT  = "test-project"
        CLANKER_LLM_REGION   = "global"
      } : nonsensitive(google_secret_manager_secret_version.core[name].secret_data) == value
    ])
    error_message = "The core must call Gemini on Vertex AI in its project at the global endpoint (cmd/clanker/llm.go)."
  }

  assert {
    condition     = contains(keys(google_project_service.home), "aiplatform.googleapis.com")
    error_message = "The stack must enable Vertex AI, which the core calls."
  }

  assert {
    condition = (
      google_project_iam_custom_role.core_model.role_id == "clanker_test_core_model" &&
      toset(google_project_iam_custom_role.core_model.permissions) == toset(["aiplatform.endpoints.predict"])
    )
    error_message = "The role of the model must hold aiplatform.endpoints.predict and nothing more."
  }

  assert {
    condition = (
      google_project_iam_member.core_calls_model.role == google_project_iam_custom_role.core_model.name &&
      google_project_iam_member.core_calls_model.member == "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com"
    )
    error_message = "Only the core may call the model."
  }
}

run "a_model_of_a_role_becomes_a_setting_of_the_core" {
  command = apply

  variables {
    env_name      = "test-2"
    vertex_models = { author = "gemini-3.5-flash", triage = "gemini-3.8-flash" }
  }

  assert {
    condition = (
      nonsensitive(google_secret_manager_secret_version.core["CLANKER_LLM_MODEL_AUTHOR"].secret_data) == "gemini-3.5-flash" &&
      nonsensitive(google_secret_manager_secret_version.core["CLANKER_LLM_MODEL_TRIAGE"].secret_data) == "gemini-3.8-flash" &&
      !contains(keys(google_secret_manager_secret.core), "CLANKER_LLM_MODEL_REVIEWER") &&
      !contains(keys(google_secret_manager_secret.core), "CLANKER_LLM_MODEL")
    )
    error_message = "Each model of vertex_models must become the setting of its role, and no other role may get one."
  }

  assert {
    condition     = google_project_iam_custom_role.core_model.role_id == "clanker_test_2_core_model"
    error_message = "The ID of a custom role has underscores in place of the hyphens of the environment."
  }
}

run "a_model_of_a_role_that_does_not_exist_fails_the_plan" {
  command = plan

  variables {
    vertex_models = { approver = "gemini-3.5-flash" }
  }

  expect_failures = [var.vertex_models]
}

run "a_model_with_the_prefix_of_the_route_fails_the_plan" {
  command = plan

  variables {
    vertex_models = { author = "google/gemini-3.5-flash" }
  }

  expect_failures = [var.vertex_models]
}

run "a_third_t3_approver_fails_the_plan" {
  command = plan

  variables {
    t3_approvers = 3
  }

  expect_failures = [var.t3_approvers]
}

run "the_service_accounts_fit_an_environment_of_13_characters" {
  command = plan

  variables {
    env_name = "abcdefghijklm"
  }

  assert {
    condition = (
      google_service_account.core.account_id == "clanker-abcdefghijklm-core" &&
      length(google_service_account.keycloak.account_id) <= 30
    )
    error_message = "The service accounts must fit the 30 characters of an ID."
  }
}

run "an_environment_name_of_14_characters_fails_the_plan" {
  command = plan

  variables {
    env_name = "abcdefghijklmn"
  }

  expect_failures = [var.env_name]
}

run "a_subnet_of_another_network_fails_the_plan" {
  command = plan

  override_data {
    target = data.google_compute_subnetwork.this
    values = {
      network                  = "https://www.googleapis.com/compute/v1/projects/test-project/global/networks/other"
      private_ip_google_access = true
    }
  }

  expect_failures = [data.google_compute_subnetwork.this]
}

run "a_subnet_without_private_google_access_fails_the_plan" {
  command = plan

  override_data {
    target = data.google_compute_subnetwork.this
    values = {
      network                  = "https://www.googleapis.com/compute/v1/projects/test-project/global/networks/net"
      private_ip_google_access = false
    }
  }

  expect_failures = [data.google_compute_subnetwork.this]
}

run "a_removal_leaves_the_apis_enabled" {
  command = plan

  assert {
    condition     = alltrue([for service in google_project_service.home : !service.disable_on_destroy])
    error_message = "A removal must not disable an API that other people of the project use."
  }
}

run "the_registry_removes_untagged_images" {
  command = plan

  assert {
    condition = (
      google_artifact_registry_repository.core.repository_id == "clanker-test-core" &&
      google_artifact_registry_repository.core.format == "DOCKER" &&
      anytrue([
        for policy in google_artifact_registry_repository.core.cleanup_policies :
        policy.action == "DELETE" && policy.condition[0].tag_state == "UNTAGGED"
      ])
    )
    error_message = "The registry of the release images must remove images that lost their tag."
  }

  assert {
    condition     = output.image_registry == "us-central1-docker.pkg.dev/test-project/clanker-test-core"
    error_message = "image_registry must be the path of the repository."
  }
}

run "phase_1_has_no_core_and_the_bucket_of_the_images" {
  command = apply

  assert {
    condition = (
      length(google_compute_region_instance_template.core) == 0 &&
      length(google_compute_instance_group_manager.core) == 0 &&
      length(google_compute_region_backend_service.core.backend) == 0 &&
      output.core_group == ""
    )
    error_message = "Phase 1 must have no template and no group of the core, and no backend."
  }

  assert {
    condition = (
      google_storage_bucket.images.name == "clanker-test-core-test-project" &&
      google_storage_bucket.images.location == "us-central1" &&
      google_storage_bucket.images.uniform_bucket_level_access &&
      google_storage_bucket.images.public_access_prevention == "enforced" &&
      google_storage_bucket.images.force_destroy &&
      one(one(google_storage_bucket.images.lifecycle_rule).condition).age == 1 &&
      one(one(google_storage_bucket.images.lifecycle_rule).action).type == "Delete" &&
      google_storage_bucket.images.soft_delete_policy[0].retention_duration_seconds == 0 &&
      output.image_bucket == google_storage_bucket.images.name
    )
    error_message = "The bucket of the images must be private, in the region, and delete an object after a day."
  }

  assert {
    condition     = contains(keys(google_project_service.home), "storage.googleapis.com")
    error_message = "The stack must enable Cloud Storage for the import of the image."
  }
}

run "phase_2_runs_the_core_on_one_vm_without_an_external_address" {
  command = apply

  variables {
    core_image = "projects/test-project/global/images/clanker-test-core-v0-5-0"
  }

  assert {
    condition = (
      google_compute_region_instance_template.core[0].machine_type == "e2-small" &&
      google_compute_region_instance_template.core[0].region == "us-central1" &&
      startswith(google_compute_region_instance_template.core[0].name_prefix, "clanker-test-core-")
    )
    error_message = "The core must be an e2-small of a template in the region."
  }

  assert {
    condition = alltrue([
      for disk in google_compute_region_instance_template.core[0].disk :
      disk.source_image == var.core_image && disk.boot && disk.auto_delete &&
      disk.disk_type == "pd-balanced" && disk.disk_size_gb == 10 &&
      disk.labels == tomap({ clanker_env = "test", clanker_layer = "home" })
    ])
    error_message = "The boot disk must be a pd-balanced disk of 10 GB of the image, with the labels."
  }

  assert {
    condition = alltrue([
      for nic in google_compute_region_instance_template.core[0].network_interface :
      nic.nic_type == "VIRTIO_NET" && length(nic.access_config) == 0 &&
      length(nic.ipv6_access_config) == 0 &&
      nic.subnetwork == data.google_compute_subnetwork.this.self_link
    ])
    error_message = "The core must have virtio-net in the subnet and no external address."
  }

  assert {
    condition = (
      google_compute_region_instance_template.core[0].service_account[0].email == google_service_account.core.email &&
      contains(google_compute_region_instance_template.core[0].service_account[0].scopes, "cloud-platform")
    )
    error_message = "The core must run as its own account with the scope cloud-platform."
  }

  assert {
    condition = (
      google_compute_region_instance_template.core[0].metadata == tomap({ clanker-env = "test" }) &&
      google_compute_region_instance_template.core[0].labels == tomap({ clanker_env = "test", clanker_layer = "home" })
    )
    error_message = "The metadata must name only the environment: the core reads every other setting from Secret Manager."
  }

  assert {
    condition = alltrue([
      for shielded in google_compute_region_instance_template.core[0].shielded_instance_config :
      !shielded.enable_secure_boot && !shielded.enable_vtpm && !shielded.enable_integrity_monitoring
    ])
    error_message = "The x86-64 image boots without UEFI, so the core cannot be a Shielded VM."
  }
}

run "the_group_heals_the_core_on_livez_and_replaces_it_without_a_surge" {
  command = apply

  variables {
    core_image = "projects/test-project/global/images/clanker-test-core-v0-5-0"
  }

  assert {
    condition = (
      google_compute_instance_group_manager.core[0].name == "clanker-test-core" &&
      google_compute_instance_group_manager.core[0].zone == "us-central1-a" &&
      google_compute_instance_group_manager.core[0].target_size == 1 &&
      google_compute_instance_group_manager.core[0].version[0].instance_template == google_compute_region_instance_template.core[0].self_link &&
      output.core_group == "clanker-test-core" && output.core_zone == "us-central1-a"
    )
    error_message = "The group must hold one core of the template, in the zone of Keycloak."
  }

  assert {
    condition = (
      google_compute_instance_group_manager.core[0].auto_healing_policies[0].health_check == google_compute_region_health_check.core.id &&
      google_compute_instance_group_manager.core[0].auto_healing_policies[0].initial_delay_sec == 300 &&
      google_compute_region_health_check.core.http_health_check[0].request_path == "/livez" &&
      google_compute_region_health_check.core.http_health_check[0].port == 7070
    )
    error_message = "The group must recreate a core that fails /livez on 7070, after 5 minutes."
  }

  assert {
    condition = (
      google_compute_instance_group_manager.core[0].update_policy[0].type == "PROACTIVE" &&
      google_compute_instance_group_manager.core[0].update_policy[0].minimal_action == "REPLACE" &&
      google_compute_instance_group_manager.core[0].update_policy[0].max_surge_fixed == 0 &&
      google_compute_instance_group_manager.core[0].update_policy[0].max_unavailable_fixed == 1
    )
    error_message = "A new template must replace the core at once, with no second core."
  }

  assert {
    condition = (
      one(google_compute_instance_group_manager.core[0].named_port).name == "http" &&
      one(google_compute_instance_group_manager.core[0].named_port).port == 7070 &&
      google_compute_instance_group_manager.core[0].all_instances_config[0].labels == tomap({ clanker_env = "test", clanker_layer = "home" }) &&
      google_compute_instance_group_manager.core[0].wait_for_instances &&
      google_compute_instance_group_manager.core[0].wait_for_instances_status == "STABLE"
    )
    error_message = "The group must name the port of the backend service, label its VMs and make the apply wait."
  }

  assert {
    condition = (
      length(google_compute_region_backend_service.core.backend) == 1 &&
      one(google_compute_region_backend_service.core.backend).group == google_compute_instance_group_manager.core[0].instance_group &&
      one(google_compute_region_backend_service.core.backend).balancing_mode == "UTILIZATION"
    )
    error_message = "The group of the core must be the one backend of its backend service."
  }
}

run "phase_1_of_a_run_on_an_installation_keeps_the_core_until_phase_2" {
  command = plan

  variables {
    core_image       = "projects/test-project/global/images/clanker-test-core-v0-5-0"
    core_update_type = "OPPORTUNISTIC"
  }

  assert {
    condition = (
      google_compute_instance_group_manager.core[0].update_policy[0].type == "OPPORTUNISTIC" &&
      google_compute_instance_group_manager.core[0].update_policy[0].max_surge_fixed == 0
    )
    error_message = "Phase 1 on an installation must not replace the core."
  }
}

run "the_image_of_the_core_is_an_image_of_a_project" {
  command = plan

  variables {
    core_image = "https://www.googleapis.com/compute/v1/projects/test-project/global/images/x"
  }

  expect_failures = [var.core_image]
}

run "the_group_takes_a_new_template_in_one_of_two_ways" {
  command = plan

  variables {
    core_update_type = "NONE"
  }

  expect_failures = [var.core_update_type]
}

run "phase_1_has_no_runner" {
  command = apply

  assert {
    condition = (
      length(google_service_account.runner) == 0 &&
      length(google_cloud_run_v2_job.runner) == 0 &&
      length(google_cloud_run_v2_job_iam_member.core) == 0 &&
      !contains(keys(google_secret_manager_secret.core), "CLANKER_GCP_RUNNER")
    )
    error_message = "Phase 1 must have no runner account, no runner job and no CLANKER_GCP_RUNNER."
  }

  assert {
    condition     = contains(keys(google_project_service.home), "run.googleapis.com")
    error_message = "The stack must enable Cloud Run for the runners."
  }
}

run "phase_2_has_a_job_and_an_account_for_each_identity" {
  command = apply

  variables {
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = (
      toset(keys(google_cloud_run_v2_job.runner)) == toset(["planner", "applier-10-network",
      "applier-20-cluster", "applier-30-data", "applier-40-platform", "applier-50-app"]) &&
      toset(keys(google_service_account.runner)) == toset(keys(google_cloud_run_v2_job.runner))
    )
    error_message = "Each identity of internal/gcprunner, the planner and the applier of each layer above 00-bootstrap, must have a job and an account."
  }

  assert {
    condition = (
      google_service_account.runner["planner"].account_id == "clanker-test-core-rp" &&
      google_service_account.runner["applier-10-network"].account_id == "clanker-test-core-r10" &&
      google_service_account.runner["applier-50-app"].account_id == "clanker-test-core-r50" &&
      length(distinct([for account in google_service_account.runner : account.account_id])) == 6
    )
    error_message = "Each runner account must be clanker-<env>-core-<end> of its own identity."
  }

  assert {
    condition = alltrue([
      for identity, job in google_cloud_run_v2_job.runner :
      job.name == "clanker-test-core-${identity}" && job.location == "us-central1" &&
      job.template[0].template[0].service_account == google_service_account.runner[identity].email
    ])
    error_message = "Each job must be clanker-<env>-core-<identity> in the region, and run as the account of its identity."
  }

  assert {
    condition     = contains(keys(google_secret_manager_secret.core), "CLANKER_GCP_RUNNER")
    error_message = "Phase 2 must write CLANKER_GCP_RUNNER."
  }
}

run "each_job_runs_one_task_of_the_runner_index_and_never_again" {
  command = apply

  variables {
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = alltrue([
      for job in google_cloud_run_v2_job.runner :
      job.template[0].task_count == 1 &&
      job.template[0].template[0].max_retries == 0 &&
      job.template[0].template[0].execution_environment == "EXECUTION_ENVIRONMENT_GEN2" &&
      job.template[0].template[0].timeout == "4500s" &&
      !job.deletion_protection
    ])
    error_message = "Each job must run one task on gen2 with no retry, which would apply again, for 75 minutes, and let the removal delete it."
  }

  assert {
    condition = alltrue([
      for job in google_cloud_run_v2_job.runner :
      length(job.template[0].template[0].containers) == 1 &&
      job.template[0].template[0].containers[0].name == "runner" &&
      job.template[0].template[0].containers[0].image == "us-central1-docker.pkg.dev/test-project/clanker-test-core/runner@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" &&
      length(coalesce(job.template[0].template[0].containers[0].command, [])) == 0 &&
      length(coalesce(job.template[0].template[0].containers[0].args, [])) == 0 &&
      job.template[0].template[0].containers[0].resources[0].limits == tomap({ cpu = "1", memory = "2Gi" })
    ])
    error_message = "Each job must run the entry point of the runner image of the registry of the home by its digest, in the container runner, with 1 vCPU and 2 GiB."
  }
}

run "each_job_reaches_only_private_ranges_through_the_subnet" {
  command = apply

  variables {
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = alltrue([
      for job in google_cloud_run_v2_job.runner :
      job.template[0].template[0].vpc_access[0].egress == "PRIVATE_RANGES_ONLY" &&
      job.template[0].template[0].vpc_access[0].connector == null &&
      length(job.template[0].template[0].vpc_access[0].network_interfaces) == 1 &&
      job.template[0].template[0].vpc_access[0].network_interfaces[0].network == var.network &&
      job.template[0].template[0].vpc_access[0].network_interfaces[0].subnetwork == var.subnet
    ])
    error_message = "Each job must send the traffic for private ranges, the load balancer of the core, through the subnet by Direct VPC egress."
  }

  assert {
    condition = alltrue([
      for job in google_cloud_run_v2_job.runner :
      tolist(job.template[0].template[0].vpc_access[0].network_interfaces[0].tags) == tolist(["clanker-test-core-runner"])
    ])
    error_message = "Each job must have the network tag clanker-<env>-core-runner, which the egress rules of the runners target."
  }
}

run "the_runners_reach_only_the_load_balancer_and_the_google_apis_in_the_network" {
  command = apply

  variables {
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = (
      google_compute_firewall.runner_core.direction == "EGRESS" &&
      google_compute_firewall.runner_core.network == var.network &&
      tolist(google_compute_firewall.runner_core.target_tags) == tolist(["clanker-test-core-runner"]) &&
      tolist(google_compute_firewall.runner_core.destination_ranges) == tolist(["10.20.0.5/32"]) &&
      length(google_compute_firewall.runner_core.allow) == 1 &&
      one(google_compute_firewall.runner_core.allow).protocol == "tcp" &&
      tolist(one(google_compute_firewall.runner_core.allow).ports) == tolist(["443"]) &&
      length(google_compute_firewall.runner_core.deny) == 0 &&
      google_compute_firewall.runner_core.target_service_accounts == null
    )
    error_message = "The runners may reach only the address of the load balancer, on 443, by the tag of the jobs."
  }

  assert {
    condition = (
      google_compute_firewall.runner_deny.direction == "EGRESS" &&
      google_compute_firewall.runner_deny.network == var.network &&
      tolist(google_compute_firewall.runner_deny.target_tags) == tolist(["clanker-test-core-runner"]) &&
      tolist(google_compute_firewall.runner_deny.destination_ranges) == tolist(["0.0.0.0/0"]) &&
      length(google_compute_firewall.runner_deny.allow) == 0 &&
      length(google_compute_firewall.runner_deny.deny) == 1 &&
      one(google_compute_firewall.runner_deny.deny).protocol == "all" &&
      length(coalesce(one(google_compute_firewall.runner_deny.deny).ports, [])) == 0 &&
      google_compute_firewall.runner_deny.target_service_accounts == null
    )
    error_message = "The runners must be denied every other address of the network, also the endpoint of the database."
  }

  assert {
    condition = (
      google_compute_firewall.runner_apis.direction == "EGRESS" &&
      google_compute_firewall.runner_apis.network == var.network &&
      tolist(google_compute_firewall.runner_apis.target_tags) == tolist(["clanker-test-core-runner"]) &&
      toset(google_compute_firewall.runner_apis.destination_ranges) == toset(["199.36.153.8/30", "199.36.153.4/30"]) &&
      length(google_compute_firewall.runner_apis.allow) == 1 &&
      one(google_compute_firewall.runner_apis.allow).protocol == "tcp" &&
      tolist(one(google_compute_firewall.runner_apis.allow).ports) == tolist(["443"]) &&
      length(google_compute_firewall.runner_apis.deny) == 0 &&
      google_compute_firewall.runner_apis.target_service_accounts == null
    )
    error_message = "The runners may reach the ranges of Private Google Access (199.36.153.8/30, 199.36.153.4/30) on 443 only, by the tag of the jobs."
  }

  assert {
    condition = (
      google_compute_firewall.runner_core.priority == 10 &&
      google_compute_firewall.runner_apis.priority == 10 &&
      google_compute_firewall.runner_deny.priority == 11 &&
      alltrue([
        for rule in [google_compute_firewall.relay, google_compute_firewall.load_balancer, google_compute_firewall.keycloak] :
        rule.priority > google_compute_firewall.runner_deny.priority
      ])
    )
    error_message = "The allow rules of the runners must have priority 10 and the deny 11, before every other rule of the home."
  }
}

run "the_core_may_run_watch_and_cancel_each_job_and_nothing_more" {
  command = apply

  variables {
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = (
      length(google_cloud_run_v2_job_iam_member.core) == 12 &&
      alltrue([
        for key, binding in google_cloud_run_v2_job_iam_member.core :
        binding.member == "serviceAccount:clanker-test-core@test-project.iam.gserviceaccount.com" &&
        binding.location == "us-central1" &&
        binding.name == google_cloud_run_v2_job.runner[split("/", key)[0]].name &&
        contains(["roles/run.jobsExecutorWithOverrides", "roles/run.viewer"], binding.role)
      ]) &&
      length(distinct([for binding in google_cloud_run_v2_job_iam_member.core : "${binding.name} ${binding.role}"])) == 12
    )
    error_message = "The core must have roles/run.jobsExecutorWithOverrides and roles/run.viewer on each job, and no other role on a job."
  }
}

run "no_runner_account_has_a_role" {
  command = apply

  variables {
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = length(setintersection(
      toset([for account in google_service_account.runner : account.member]),
      toset(concat(
        [google_project_iam_member.core_lists_secrets.member, google_project_iam_member.keycloak_writes_logs.member,
        google_project_iam_member.core_calls_model.member],
        [for binding in google_secret_manager_secret_iam_member.core : binding.member],
        [google_secret_manager_secret_iam_member.bootstrap.member],
        [for binding in google_secret_manager_secret_iam_member.written_read : binding.member],
        [for binding in google_secret_manager_secret_iam_member.written_write : binding.member],
        [for binding in google_secret_manager_secret_iam_member.idp : binding.member],
        [google_artifact_registry_repository_iam_member.keycloak_pulls.member],
        [for binding in google_cloud_run_v2_job_iam_member.core : binding.member],
      )),
    )) == 0
    error_message = "No runner account may have a role: any program of its job can get its token."
  }
}

# tests/runner-setting.json is the setting that cmd/clanker reads in
# TestTheCoreReadsTheRunnerSettingOfTheHomeStack. A mock provider gives each account a random
# email and unique ID, so the run compares those with the account of each identity.
run "the_runner_setting_is_the_json_that_the_core_reads" {
  command = apply

  variables {
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = jsondecode(nonsensitive(google_secret_manager_secret_version.core["CLANKER_GCP_RUNNER"].secret_data)) == merge(
      jsondecode(file("tests/runner-setting.json")),
      {
        runners = {
          for identity, runner in jsondecode(file("tests/runner-setting.json")).runners :
          identity => merge(runner, {
            email     = google_service_account.runner[identity].email
            unique_id = google_service_account.runner[identity].unique_id
          })
        }
      },
    )
    error_message = "CLANKER_GCP_RUNNER must be tests/runner-setting.json, with the email and the unique ID of the account of each identity."
  }
}

run "the_runner_accounts_and_jobs_fit_an_environment_of_13_characters" {
  command = plan

  variables {
    env_name            = "abcdefghijklm"
    runner_image_digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = (
      alltrue([for account in google_service_account.runner : length(account.account_id) <= 30]) &&
      alltrue([for job in google_cloud_run_v2_job.runner : length(job.name) <= 49])
    )
    error_message = "The runner accounts must fit the 30 characters of an ID, and the jobs 49 characters."
  }
}

run "a_runner_image_by_tag_fails_the_plan" {
  command = plan

  variables {
    runner_image_digest = "v0.5.0"
  }

  expect_failures = [var.runner_image_digest]
}
