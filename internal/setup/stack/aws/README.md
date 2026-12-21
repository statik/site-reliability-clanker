# Home stack on AWS

This OpenTofu root module creates the home of the control plane on AWS: everything that must
exist before layer `10-network`. It is not a layer of `platform/CONTRACT.md`, and it is not in
`platform/`, so the forge of the control plane does not get it. The binary carries it
(`internal/setup/stack`). The installer applies it from a copy.

It has one local state. The owner keeps it: it holds the database password, the client
secret, the passwords of the two Keycloak users and the signing key of the broker. Put it at
a path that only the owner can read:

```
tofu init -backend-config=path=<directory with mode 0700>/home.tfstate
```

## What it creates

The stack uses an existing VPC and changes nothing in it.

| Part | Resources |
|---|---|
| Load balancer | Internal Application Load Balancer in the private subnets. ACM certificate for `src-<env>.<zone>` and `src-<env>-idp.<zone>`, validated with DNS records in the zone. Alias records for the two names. HTTPS listener (TLS 1.3 and 1.2) with one host rule for each name, a rule that redirects the root of the Keycloak name to the dashboard, and an HTTP listener that redirects to HTTPS |
| Core (phase 2) | Launch template (the Nanos image, `t4g.small`, a root volume `/dev/sda1` of gp3 with the size of the image, IMDSv2 required, no key pair, the instance profile, the required tags on the instance and its volume) and an auto scaling group of one. Its health check is the health check of the load balancer on `/livez`, port 7070: the liveness of the core, 200 also while it waits for the writer lock or its database |
| Database | RDS for PostgreSQL 18 (the current minor version of RDS), `database_instance_class` (`db.t4g.micro` for a test environment, `db.t4g.small` for production), 20 GiB gp3 that RDS grows by itself up to 100 GiB, encrypted, private, in one zone or with a standby in a second zone (`database_multi_az`), automatic backups for `database_backup_days` (7 by default) with point-in-time restore, deletion protection. The destroy takes no final snapshot: the removal takes it before (see "Backups, snapshots and restore"). Its own parameter group (see "The parameters of the database") and four CloudWatch alarms. The URL has `sslmode=require` and a statement timeout of 5 minutes |
| Settings | A customer KMS key (deletion window of 7 days) and SecureString parameters below `/src/<env>`. Keycloak's own parameters are below `/src/<env>/idp`. Three parameters are the slots of the settings of the Slack app, which the core writes itself (see "The settings that the core writes") |
| Roles | The role of the core (the broker principal of `00-bootstrap`) with its instance profile. It may read why AWS denied a call of a failed job (`iam:GetRequestAuthorizationDetails`, `sts:DecodeAuthorizationMessage`), not the documents of the policies. Before an approval it asks the IAM simulator whether the applier role of a layer may make the calls of a plan (`iam:SimulatePrincipalPolicy` on the five applier roles of its environment only), and for a call that the simulator cannot take it reads the three scope policies of its environment and evaluates them itself (`iam:GetPolicy`, `iam:GetPolicyVersion` on those policies only). After each apply it reads the calls of the session from the event history of CloudTrail (`cloudtrail:LookupEvents`, which has no resource type, so it reads the management events of the whole account). With `bedrock_models` it may invoke the chosen inference profiles of Amazon Bedrock and the foundation models that they route to. It may write the three settings of the Slack app (`ssm:PutParameter` on those three parameters, and `kms:Encrypt` and `kms:GenerateDataKey` through Parameter Store for them only), and no other setting. The execution roles of the runner and of Keycloak. No task role |
| Registry | ECR repositories `clanker-<env>/runner` for the runner image and `clanker-<env>/<application_name>` for the images of the application (`image_registry` is `<registry>/clanker-<env>`), each with a lifecycle policy (see "Old images") |
| Runners | ECS cluster, log group (7 days) and, in phase 2, the Fargate task definition (ARM64, 1 vCPU, 2 GiB) with the runner image by its digest |
| Keycloak | Log group (7 days), Fargate task definition (ARM64, 1 vCPU, 2 GiB) and a service of one task behind the load balancer. Keycloak 26.8.2, pinned by digest, in production mode with `--db=dev-file` |
| Security groups | Load balancer: 443 and 80 from each associated address range of the VPC, from each range of `access_cidrs` and, when `router_security_group_id` is set, from that group. Core: 7070 from the load balancer and the runners. Keycloak: 8080 from the load balancer. Database: 5432 from the core. The core, the runners and Keycloak send to any address through the NAT gateway |

Every resource gets the tags of `required_tags` and `clanker_env = <env>`. The launch template
puts the same tags on the request of `ec2:RunInstances`, because some organizations deny a
launch without them.

### The settings of the core

The core reads the parameters directly below `/src/<env>` (`CLANKER_PARAMETER_PATH`) when it
starts. The image of the core holds no setting of an installation, so one image of a release
fits every account. The launch template gives the instance the user data
`{"env": "<env_name>", "region": "<region>", "parameter_path": "/src/<env_name>"}`, and the
core, which starts with `--instance-settings`, reads it with IMDSv2 before it reads the
parameters.

| Parameter | Value |
|---|---|
| `CLANKER_DATABASE_URL` | `postgres://clanker:<password>@<RDS host>:5432/clanker?sslmode=require&options=-c%20statement_timeout%3D5min`. pgx and libpq send the option when they connect, so each connection of the core stops a statement after 5 minutes |
| `CLANKER_SIGNING_KEY` | An Ed25519 private key of the broker in base64: the seed, then the public key, as Go keeps it. 64 random bytes are not a key: the core could not check its own grants |
| `CLANKER_PUBLIC_URL` | `https://src-<env>.<zone>` |
| `CLANKER_OIDC_ISSUER` | `https://src-<env>-idp.<zone>/realms/<realm>` |
| `CLANKER_OIDC_CLIENT_ID` | The first client of the realm |
| `CLANKER_OIDC_CLIENT_SECRET` | Random, also in `/src/<env>/idp` for Keycloak |
| `CLANKER_ADMIN_EMAIL` | `admin@src-<env>-idp.<zone>` |
| `CLANKER_APPROVER_EMAILS` | `approver@src-<env>-idp.<zone>`: the core makes this user an approver when it starts. A T3 change needs this user when `t3_approvers` is 2; with 1 the user can approve but need not |
| `CLANKER_T3_APPROVERS` | `t3_approvers`, 1 or 2: the number of people who must approve a T3 change. The core writes it into `policy/approvals.json` of its runbooks repository at its first start. After that start the file in the forge rules, and a new value changes nothing. Without `t3_approvers` there is no parameter, and the core keeps the file of its source files, which says 2 |
| `CLANKER_AWS_RUNNER` | Phase 2: cluster, task definition, container, private subnets and the runner security group |
| `CLANKER_AWS_LAYER_VARIABLES` | The inputs of layers 10 to 50 that belong to this account: `existing_network_id`, `existing_private_subnet_ids`, `image_registry`, `required_tags` (the required tags, which each layer puts on what it creates), `operator_principal_arn` (the role of the person who applies this stack), `dns_zone_id` and `app_domain` (the record of the host names of the packs), and `cluster_api_cidrs` and `cluster_api_security_group_ids` (the access ranges, and the groups of the core, the runners and the router, which the private API server of `20-cluster` admits) |
| `OPENROUTER_API_KEY` | Only with the input `model_api_key` |
| `CLANKER_PACK_CONNECT_LICENSE_KEY`, `CLANKER_PACK_CONNECT_VM_LICENSE_KEY` | Only with the input `connect_license_key`: the licence key of the packs `connect` and `connect-vm` |
| `CLANKER_LLM_PROVIDER` | `bedrock`, only with the input `bedrock_models` |
| `CLANKER_LLM_MODEL_<ROLE>` | The inference profile of each role of `bedrock_models`. The core calls Bedrock in the region of `AWS_REGION` with the role of its instance |
| `CLANKER_AWS_BOOTSTRAP` | A placeholder for the outputs of `00-bootstrap` (`tofu output -json`). `clanker bootstrap --cloud aws --parameter-path <parameter_path> --kms-key <parameter_key_arn>` overwrites the parameter as a SecureString with that key, as the person who applies this stack. The stack ignores later changes of the value. With the placeholder the core does not start |

### The settings that the core writes

The core writes three settings itself (`internal/ownsettings`): the Slack app that an admin
connects on the dashboard (`ops/chat/README.md`).

| Parameter | Value |
|---|---|
| `CLANKER_SLACK_BOT_TOKEN`, `CLANKER_SLACK_APP_TOKEN`, `CLANKER_SLACK_CHANNEL` | The stack makes each with the placeholder `not set: the core writes this setting`, because a parameter cannot be empty, and ignores later changes of the value. The core reads the placeholder as no setting |

The role of the core may write these three parameters and no other setting. It clears a
setting by writing the placeholder back, so it has no right to delete. A delete would also
leave the stack to make the parameter again at its next apply. Parameter Store keeps the
values before in the history of each parameter, and the provider reads the value into the
state at each refresh, as it does for the other settings.

No value holds the address of an instance: people, Keycloak (the redirect URI) and the
collector (output `collector_endpoint`) reach the core by its name. The runners get the
private address of the core from the core, for each task.

### The parameters of the database

The database has its own parameter group, `clanker-<env>-core-pg18-<suffix>`, of the family
`postgres18`. Each parameter is dynamic. `database.tf` gives the reason for each value.

| Parameter | Value | Why |
|---|---|---|
| `tcp_keepalives_idle`, `tcp_keepalives_interval`, `tcp_keepalives_count` | 30, 10, 3 | A core that stops without closing its connection leaves its session and its writer lock (#293). PostgreSQL ends such a session within about one minute, not after the two hours of the operating system |
| `idle_in_transaction_session_timeout` | 60000 (1 minute) | The transactions of the core last milliseconds. A session that waits in an open transaction holds its locks |
| `log_lock_waits` | 1 | A wait for a lock longer than one second writes a line with the process that holds it, in the PostgreSQL log of the instance |

The statement timeout is not in the group: it applies to the connections of the core only,
through the option in `CLANKER_DATABASE_URL`. 5 minutes leaves room for the longest statements
of the core: the check of the whole audit chain reads every event in one statement, and the
change of the schema at the start has 30 seconds.

RDS reads a parameter group that is new to an instance only at a restart. A database that
existed before this group therefore shows the group as `pending-reboot` after phase 1. The
installer then restarts it once, in the step "Apply the parameters of the database" right
before phase 2 (`rds:DescribeDBInstances`, `rds:RebootDBInstance`), and waits until it is
available with the group `in-sync`. The core that runs loses its database for that time,
and when its health check fails the auto scaling group can replace it once from the launch
template that it ran; phase 2 then replaces it. Each later run finds the group `in-sync` and restarts nothing. A new major
version of PostgreSQL needs a group of its family: the group has a name prefix and
`create_before_destroy`, so the new group exists before the instance moves to it.

### Alarms

Four CloudWatch alarms watch the database, each over 3 periods of 5 minutes:
`clanker-<env>-database-free-storage` (less than 1 GiB free), `-cpu-credits` (fewer than 20
CPU credits; RDS runs a t4g class in the unlimited mode and bills the extra CPU time),
`-connections` (more than 20; the core holds two) and `-freeable-memory` (less than 100 MiB).
The stack has no notification channel, so they have no action. CloudWatch shows their state.
The core can read them later with `cloudwatch:DescribeAlarms` on the names
`clanker-<env>-database-*` and record an alarm in the state `ALARM` as a finding.

### Backups, snapshots and restore

- **Automatic backups.** RDS keeps a backup of each day and the log of each change for
  `database_backup_days` (7 to 35, default 7), so the database can go back to any second of
  them (point-in-time restore). The wizard asks for the days on Names and tags;
  `clanker install --backup-days` sets them. Backup storage up to the size of the database
  is free; more costs 0.095 USD per GiB-month.
- **Deletion protection.** RDS refuses to delete the database. The removal turns the
  protection off as its own step, after the person confirmed the removal and after the final
  snapshot (`rds:ModifyDBInstance`). A destroy by hand needs the same step first.
- **Before an upgrade.** When a run changes the release of the core, the step "Take a
  snapshot of the database before the upgrade" runs before the restart for the parameters
  and before phase 2, whose new core can change the schema. It takes the manual snapshot
  `clanker-<env>-core-upgrade-<from>-to-<to>-<UTC time>` with the required tags and the tag
  of the environment once the database is available (RDS refuses a snapshot while it backs
  up or changes), waits until the snapshot is available (up to 60 minutes), and deletes the
  older snapshots of upgrades of the environment except the newest 3. `install.json` keeps
  the name until the run ends, so a run after a failure waits for the same snapshot. A run
  of the release that runs, for example a rebuild under the same release, takes none; the
  automatic backups cover it.
- **Final snapshot.** The removal takes the manual snapshot `clanker-<env>-core-final-<UTC
  time>` after it stopped the core, unless the person chose none (the box on Remove,
  `clanker uninstall --final-snapshot=false`). RDS keeps it until someone deletes it: 0.095
  USD per GiB of the storage each month, at most 1.90 USD a month for 20 GiB.
  `install.json` names it after the removal, until a new installation starts, and the
  check that nothing is left leaves it out. The removal deletes the snapshots of upgrades.
- **Restore drill.** `clanker restore-drill --cloud aws --env <env> [--snapshot <id>]`
  proves that a snapshot restores, without a change to the control plane. Without
  `--snapshot` it takes the newest available snapshot, manual or automatic. It makes a
  security group that admits PostgreSQL from what the load balancer admits (the ranges of the
  network, `access_cidrs`, the router group), restores the snapshot into the new private
  database `clanker-<env>-drill-<UTC time>` (`db.t4g.micro`, one zone, no deletion
  protection) in the subnets of the database, and waits until it is available (often 10 to
  30 minutes; the drill waits up to 60). It reads the user and the password from
  `CLANKER_DATABASE_URL`, connects from this machine with a session that only reads
  (`default_transaction_read_only`), and checks the whole audit chain. Then it deletes the database and the group, also when a step failed.
  This machine needs a path into the network, as it does for the dashboard. It calls
  `rds:DescribeDBSnapshots`, `rds:RestoreDBInstanceFromDBSnapshot`, `rds:AddTagsToResource`,
  `rds:DescribeDBInstances`, `rds:DeleteDBInstance`, `ec2:DescribeVpcs`,
  `ec2:CreateSecurityGroup`, `ec2:CreateTags`, `ec2:AuthorizeSecurityGroupIngress`,
  `ec2:DeleteSecurityGroup` and `ssm:GetParameter` with decryption.
- **Restore the database.** The installer does not switch the control plane to a restored
  database. By hand: set the auto scaling group of the core to no instance; rename the
  database that runs (`clanker-<env>-core-old`); restore the snapshot, or a point in time,
  as `clanker-<env>-core` with the subnet group `clanker-<env>-core`, the security group
  `clanker-<env>-database`, the parameter group of the stack and deletion protection; in a
  copy of this stack with the state of the environment, `tofu state rm aws_db_instance.core`
  and `tofu import aws_db_instance.core clanker-<env>-core`; then run the installer of the
  release of the snapshot (`--allow-downgrade` for an older one). The name of the database,
  and so `CLANKER_DATABASE_URL`, stays the same. Delete the old database when the core runs.

### Old images

- **Machine images of the core.** Each release that a run deploys registers its own image of
  the core, with a snapshot of 1 GiB. After the check of the dashboard, the last step of
  the run, "Remove the old machine images of the core", keeps the image that runs and the
  image that passed the check before it, for a rollback. It deregisters the other images of
  the environment and deletes their snapshots, and prints each one. It selects only the
  images that this account owns (`Owners=self`), whose name starts with `clanker-<env>-`
  and whose tag `clanker_env` is `<env>`: an image of the environment `<env>-eu`, an image
  without the tag and an image that another account shares stay. It deletes only the
  snapshot of the root volume of each image that it deregisters, never a snapshot by its
  tag: the snapshots of the packs carry the tag of the environment too.
- `install.json` keeps the two images that passed the check, the latest first
  (`checked_core_images`). A record of an earlier version names none, so phase 2 takes the
  image of its finished installation as the image before. Without an image before, such as
  after a first installation, the step removes nothing.
- A failure only warns, and the run passes. An image that was not deregistered stays for
  the next run. A snapshot that AWS does not delete after its image was deregistered goes
  into `install.json` (`pruned_snapshots`), and the next run and the removal delete it.
- **Runner repository.** Its lifecycle policy has three rules, and ECR applies them within
  24 hours. Rule 1 matches the exact tag of the release that phase 2 applied
  (`runner_image_tag`), the image of the task definition of the runners. One image at most
  has a tag, so the count of 1 never passes, and ECR never expires an image that a rule of a
  higher priority matches: the image stays, also after a downgrade to an image that was
  pushed long ago. Rule 2 keeps the tagged images of the last `runner_releases_kept`
  releases (default 5) by the time of their push. Rule 3 expires untagged images one day
  after their push, such as an image whose tag a new push of the same release took.
- **Application repository.** Its tags are the versions of the application. Each release
  copies them again, and the layer 50-app deploys a version by its tag, so no rule expires a
  tagged image. One rule expires untagged images one day after their push: the images whose
  tag a newer release took.
- ECR never expires an image that an image index references before the index.
- The installer of a release before these policies does not know the type
  `aws_ecr_lifecycle_policy`, so its guard refuses a plan that deletes them. Before a
  downgrade to such a release, remove them from the state in a copy of this stack with the
  state of the environment: `tofu state rm aws_ecr_lifecycle_policy.runner
  aws_ecr_lifecycle_policy.application`. The policies then stay on the repositories.

### Who can read the settings

- The key policy lets the account manage the key, but not use it, so no IAM policy can
  grant its use. `applier-30-data` has `kms:Decrypt` on every key.
- Only three principals can decrypt, and only through Parameter Store: the role that applies
  this stack (the provider reads each parameter back), the role of the core (parameters below
  `/src/<env>`), and the execution role of Keycloak (parameters below `/src/<env>/idp`).
- The role of the core encrypts with the key, through Parameter Store, only the inputs of the
  host packs and the three settings of the Slack app.
- The permission boundary of the agent roles denies `ssm:GetParameter*` below `/src`.

### Keycloak

Keycloak imports the realm of the input `keycloak_realm`: the content of
`internal/setup/stack/keycloak-realm.json`, which the binary carries and the installer gives.

Keycloak keeps a `${NAME}` whose variable is not set as literal text. Two checks stop that:

- The plan fails when the realm reads a variable that the container does not get.
- The entry point `keycloak-start.sh` stops the container when such a variable is empty. The
  service has the deployment circuit breaker, so the apply then fails.

The users are `admin@src-<env>-idp.<zone>` and `approver@src-<env>-idp.<zone>`, an approver
of the core. With `t3_approvers = 2` a T3 change needs both; with 1 the admin alone can
approve it. Their passwords are the outputs `admin_password` and
`approver_password`. Done in the wizard shows them, and
`clanker password --env <env> --user admin` prints one. Keycloak keeps its data in a file of the task: a new task imports the
realm again, and sessions end.

The stack makes no user of the master realm. The root `/` of `src-<env>-idp.<zone>` is the
welcome page of Keycloak, which then asks for an admin "with local access". A request
through the load balancer never has it: the load balancer adds `X-Forwarded-For`, and
Keycloak refuses the admin form to any request with that header, also with a forged
`127.0.0.1`. So the listener redirects the exact path `/` of that name to the dashboard
(302), which sends the person to the sign-in (#228). Every other path goes to Keycloak. A
check of Keycloak 26.8.2 showed the welcome page only at `/`: `/./`, `/;x`, `//` and paths
with `..` answer 400. `/admin/` is the admin console of the master realm, which has no
user.

## Inputs

`clanker install --cloud aws` writes the values of one account to
`~/.clanker/aws/<env>/home.tfvars` (mode 0600; see `terraform.tfvars.example`) and gives the
realm in `TF_VAR_keycloak_realm`. By hand, put them in `terraform.tfvars` here, which git
ignores.

| Input | Meaning |
|---|---|
| `env_name` | The name of the environment, the same as in `00-bootstrap` |
| `region` | The region |
| `vpc_id`, `private_subnet_ids` | The VPC, which can be one that another account shares with this one, and two private subnets or more, in different zones, with a default route to a NAT gateway or an equivalent such as a transit gateway |
| `router_security_group_id` | Optional, default `null`. The security group of a router in the VPC, such as a Tailscale subnet router. The load balancer admits it. The control plane needs no router: a peering, a VPN, a transit gateway or a router of another account that the VPC is shared from can reach it |
| `access_cidrs` | Optional, default `[]`. IPv4 address ranges outside the VPC that the load balancer admits, such as the range of a VPN. `clanker install --access-cidr` and the step Network of the wizard set them |
| `zone_id` | A public Route 53 zone of the same account |
| `required_tags` | The tags that the organization requires. `{}` for none |
| `keycloak_realm` | The realm, as JSON text |
| `core_instance_type` | Default `t4g.small`. It must match the architecture of the image |
| `database_multi_az` | Default `false`. `true` adds a standby database in a second zone (Multi-AZ), which takes over when the database or its zone fails, after a minute or two. It about doubles the price of the database (`db.t4g.small` 0.065 instead of 0.032 USD an hour, gp3 0.23 instead of 0.115 USD per GiB-month). RDS adds or removes it online, without a restart; phase 1 then takes 10 to 30 minutes more. The wizard checks it by default for production and not for a test environment; `clanker install --multi-az true` sets it. The control plane rides out the failover since #296, but the load balancer marks the core unhealthy after about 45 seconds of 503, and the group then replaces it |
| `database_backup_days` | 7 to 35, default 7: the days of the automatic backups of the database. The wizard and `clanker install --backup-days` set it |
| `database_instance_class` | `db.t4g.micro` (default, a test environment) or `db.t4g.small` (production). The wizard asks what the environment is for; `clanker install --database-class` sets it. RDS changes the class in place, and the database is away for a few minutes |
| `model_api_key` | Optional. The OpenRouter API key of the core |
| `connect_license_key` | Optional. The licence key of Posit Connect for the packs `connect` and `connect-vm`. Write it into `home.tfvars`; the installer keeps it. `home.tfvars` and the state of this stack hold it in plain text, with mode 0600. Each installation of Connect uses an activation of the key. Do not give a trial licence here: its terms allow one copy on one computer (`docs/PACKS.md` E.12) |
| `bedrock_models` | Optional, instead of `model_api_key`. The inference profile of Amazon Bedrock for each role: `triage`, `explainer`, `author`, `investigator` and `reviewer`. The stack reads the routing of each profile with GetInferenceProfile, so the person who applies it needs `bedrock:GetInferenceProfile` |
| `application_name` | Default `paperboat`. The name of the application pack, and of the repository of its images |
| `t3_approvers` | 1 or 2: the number of people who must approve a T3 change, the parameter `CLANKER_T3_APPROVERS`. The installer always gives it: 1 unless the wizard, `--t3-approvers` or `home.tfvars` says 2. Default `null`: no parameter |
| `runner_image_digest` | Phase 2 |
| `runner_image_tag` | Phase 2. The tag of the runner image of `runner_image_digest`, its release. The lifecycle policy of the runner repository never expires the image with this tag. Default `null`: no such rule |
| `runner_releases_kept` | Default 5, 2 or more: the releases whose runner images stay in the runner repository. The installer keeps the value of `home.tfvars` |
| `core_image_id` | Phase 2. It needs `runner_image_digest` |
| `core_launch_template_version` | Phase 1 of a run on an installation that exists: the version of the launch template that the group of the core runs, which the group keeps (see Upgrade below). Default `null`: the latest version |

## Order

`clanker install --cloud aws` and the wizard (`clanker setup`, its button Create) do all of
this, with the working copy in `~/.clanker/aws/<env>/stack`, the state in `home.tfstate` and
the working data of OpenTofu in `tfdata` (`TF_DATA_DIR`) next to it. Their record
`install.json` lets a run continue after a failed step and lets `clanker uninstall --cloud
aws` (or Remove in the wizard) find what is outside the state. It records the release of each
image, the image of the release that the runner image was copied from, and the SHA-256 of the
binary in each machine image of the core.

What a run deploys:

- **A release build** (the binaries and the app of a GitHub release) deploys its own release.
  It carries a manifest (`internal/release`) with the runner image and the images of the
  application by their digests in `ghcr.io`, and the SHA-256 of `clanker-linux-arm64`, the
  binary of the core. Step 5 and step 6 copy each image by its digest into the repositories
  of this stack, with the version as the tag of the runner image and the version of the
  application as the tag of each application image, and check the digest that the repository
  then holds. A tag that holds the digest already is kept. The manifest also pins the disk
  image of the core, the asset `clanker-core-arm64.img.gz`: its SHA-256, its size, the size
  of the disk in it and the Nanos kernel of the release. Step 7 streams that asset into an
  EBS snapshot with the EBS direct APIs (`StartSnapshot`, `PutSnapshotBlock` with the
  SHA-256 of each block, `CompleteSnapshot` with the SHA-256 of the snapshot), and
  completes the snapshot only when the asset has the size and the SHA-256 of the manifest.
  It then registers the image as `ops` does (arm64, root device `/dev/sda1` deleted with the
  instance, ENA, UEFI boot), but with a root volume of gp3 where `ops` gives gp2. The
  snapshot and the image carry `required_tags`,
  `clanker_env = <env>` and `Name`. A download that does not match deletes the snapshot and
  registers nothing. A run that stops during the upload leaves the snapshot in the record
  (`unfinished_snapshots`), and the next run deletes it and uploads again from the start.
  When AWS refuses to delete it, for example while its upload is pending, the run logs the
  answer of AWS, keeps the snapshot in the record for a later run or the removal, and goes
  on. The installer gives `StartSnapshot` a timeout of 60 minutes, after which AWS cancels an
  upload that gets no block. The run needs `aws`, and no Docker, no `ops` and no OpenTofu of
  this machine (see "OpenTofu" below). With another Nanos kernel than the one of the release
  (`--nanos`, or the field of the wizard), step 7 downloads `clanker-linux-arm64` of the
  release into `~/.clanker/aws/<env>/build`, checks its SHA-256 against the manifest, and
  makes the image with `ops`, which the run then needs. The copy of the images reads
  `ghcr.io` without a sign-in and never with the Docker configuration of this machine, and
  writes with a token of `ecr get-login-password`.
- **A build from a checkout**, for development: `--source DIR`, the option "Build from a
  checkout of S.R.C. (development)" of the wizard, or any development build (`make build`).
  The run builds the runner image, the binary of the core and the application images from the
  checkout with Docker buildx, as in the steps by hand below. A release build accepts only a
  checkout at its own version.

Step 1 compares the release of the run with the release of the core that runs, which the
record shows. A run of an older release stops there unless the person confirms the
downgrade (`--allow-downgrade`, or the box on the review of the wizard): the database keeps
what the newer core wrote. Its schema only adds tables and columns with defaults, so an older
core can open it, but no test ran one on a newer database. The last step reads the header
`X-Clanker-Version` of `/healthz` and fails when the core that answers names another
release than the run.

The person's own session applies this stack, and no permission boundary of S.R.C. limits
it. The installer therefore keeps itself to what this environment created:

- **Preflight.** Before the first apply, the review of the wizard and step 2 of
  `clanker install` read the free addresses of the chosen subnets
  (`AvailableIpAddressCount`), the quotas of the region that the run uses with their usage
  (Application and Network Load Balancers, EKS clusters, Fargate On-Demand vCPUs, VPC
  security groups of the region), and the names that the run creates (the two DNS names,
  the IAM roles `clanker-<env>-*`, the two buckets). Each subnet needs 16 free addresses (8
  for the load balancer, 6 for EKS, one each for the NLB and the mount target of the file
  system), and the subnets together need 44 more (the core, two databases, Keycloak, 4
  runner tasks at a time and two EKS nodes with the VPC CNI). Create does not start when
  something does not fit. A name that this environment made (its tag, or a record in the
  state of this stack) counts as its own, so a run after a failure goes on. After the first
  apply only the names are checked.
- **Plan guard.** Each apply of phase 1 and phase 2 and the removal run `tofu plan -out`,
  read the plan with `tofu show -json`, print its summary (to add, to change, to destroy),
  and apply that plan file only. The installer refuses a plan that imports a resource, or
  that updates, replaces or deletes a resource whose state does not carry
  `clanker_env = <env>`. Only the plan of the removal may replace or delete the database: a
  new database would be empty. The plan file holds the values in clear; it is readable only
  by its owner and removed after the apply.
- **Plan guard of the layers (#210).** The apply of `00-bootstrap` (step 7 of
  `clanker install`) and the destroy of each layer from `50-app` down to `00-bootstrap`
  (`clanker uninstall`) also run with the person's session, so they go through the same
  steps: a saved plan, `tofu show -json`, a summary, and the apply of that plan file only.
  The guard refuses an import, and an update, a replacement or a deletion of a resource that
  does not carry `clanker_env = <env>`. A resource type without a tag passes only when the
  resource it belongs to is in the same plan and carries the tag: a policy attachment by
  its role, a bucket setting by its bucket, a mount target by its file system, a route
  table association by its route table, a volume attachment by its volume, an access
  policy association by its cluster. A Route 53 record passes only when its name starts
  with `*.src-<env>.`, the record of the host names of the packs (40-platform). The agents
  write the states of layers 10 to 50, so no
  such resource is taken on trust. Kubernetes and Helm resources pass: they are in the
  cluster of the environment. A type that the guard does not know stops the run;
  `TestEveryTypeOfTheLayersIsKnownToTheGuard` keeps the lists complete for
  `platform/stacks/aws` and the modules that it uses.

OpenTofu: step 1 chooses the program and names it and its version in the log. The home stack
and the layers then run only that program. A release of S.R.C. runs the release of OpenTofu
that `internal/tofu/opentofu.sums` pins. The macOS app carries it next to `clanker`. A
released terminal binary downloads it once into `~/.clanker/tools/tofu/<version>`, and checks
the SHA-256 of the zip against the pin in the binary: a download that does not match installs
nothing. A development build runs the `tofu` on `PATH`. The providers stay in the plugin cache
`~/.clanker/plugin-cache` (`TF_PLUGIN_CACHE_DIR`). OpenTofu takes a provider from the cache
when the lock file of the stack has its hash for the platform, as `.terraform.lock.hcl` has.

By hand:

1. **Phase 1.** Apply without `runner_image_digest` and `core_image_id`. This creates
   everything except the runner task definition and the core. The apply waits until Keycloak
   answers the discovery document of the realm behind the load balancer.
2. Push the runner image (`make runner-image`) to `runner_repository_url`, and note its
   digest.
3. Push the images of the application for `linux/arm64` to `image_registry`
   with the build program of the pack (`apps/paperboat/build.sh --platform linux/arm64
   <image_registry>`): the core on a cloud does not publish them.
4. Build the image of the core with `ops`, with the configuration that
   `setup.ReleaseImageConfig` writes: `up --cloud aws --instance-settings --demo=false
   --addr 0.0.0.0:7070 --exit-delay=2m` as its `Args`, the Amazon DNS server as its name
   server, UEFI, and no `Env`. When the start of the core fails, the core prints the error,
   waits 2 minutes and then stops, so that the console of the instance still shows the
   error.
5. Apply `00-bootstrap` and write its outputs to `bootstrap_parameter` (see the table
   above): `clanker bootstrap --cloud aws --env <env_name> --profile <profile> --region
   <region> --broker-principal <core_role_arn> --parameter-path <parameter_path> --kms-key
   <parameter_key_arn>`. When RDS shows the parameter group of the database as
   `pending-reboot`, restart the database and wait until the group is `in-sync` (see "The
   parameters of the database").
6. **Phase 2.** Apply with `runner_image_digest` and `core_image_id`. The apply waits until
   the core answers `/livez` behind the load balancer (up to 15 minutes). While it waits,
   the installer looks at each instance that the group launches: its state in the group and
   in EC2, its target and its latest console (`ec2 get-console-output --latest`). It reads
   the state and the console every 2 seconds in the first 2 minutes of an instance and while
   it stops, and all of it every 15 seconds. It keeps the longest console of each instance:
   a stopped instance has an empty console. It interrupts the apply, so that OpenTofu saves
   its state, and fails the step with the console and the target state when the console
   shows a crash, the console shows that the start of the core failed (the line in which
   the core says that it waits before it stops, step 4; the step quotes the error before
   it), the instance shuts itself down (the core exited, as a core of an image without the
   wait does), the group replaces the instance, or the target is not healthy after the
   grace period of 300 seconds. The next run returns to the last apply that passed, which
   removes that core. The watch needs `ec2:DescribeInstances`, `ec2:GetConsoleOutput`,
   `autoscaling:DescribeAutoScalingGroups` and `elasticloadbalancing:DescribeTargetHealth`;
   when its reads fail, the apply goes on without it.
7. **Upgrade.** When the group already runs a core, a new image only changes the launch
   template: the apply starts an instance refresh and ends before the old instance stops.
   The installer then reads the instance refreshes of the group
   (`autoscaling:DescribeInstanceRefreshes`) and waits up to 15 minutes for a refresh that
   the apply started or that still runs. The dashboard is away while the one instance is
   replaced. A refresh that ends `Failed`, `Cancelled`, `RollbackSuccessful` or
   `RollbackFailed` fails the step with its reason. The check after phase 2 passes only
   when a healthy target of the load balancer is an instance of the launch template
   version that the group uses.

   Phase 1 of the upgrade applies the stack of the new release with the image that runs.
   The new release can change the launch template, such as its user data or its tags. So
   the installer reads the version of the launch template that the group runs and the
   health of its target (`autoscaling:DescribeAutoScalingGroups`,
   `elasticloadbalancing:DescribeTargetHealth`). When the load balancer reports the core of
   that version healthy, the installer gives the version as `core_launch_template_version`:
   a change of the template gets a new version that no instance uses, and the group keeps
   its version, so phase 1 starts no instance refresh. Phase 2 leaves the variable out, and
   the group replaces the core once, with the new image and the new template together
   (#293). A core that is not healthy, such as after a phase 2 that failed, is not kept:
   phase 1 returns the group to the image of the last phase 2 that passed. Phase 1 also
   writes the settings of the new release to Parameter Store while the old core runs. The
   old core read its settings when it started and does not start again in phase 1. If the
   group replaces it between the two phases, for a failed health check, the new instance
   starts from the old version, with the old image and the new settings.

The core holds the writer lock of its database (a session advisory lock of PostgreSQL)
while it runs, so that a second core waits instead of writing. The database uses the
default parameter group of RDS, whose TCP keepalives are those of the operating system:
a session whose core stopped without closing it would hold the lock for about two hours.
So the session of the lock sets short keepalives for itself (`tcp_keepalives_idle` 20 s,
`tcp_keepalives_interval` 10 s, `tcp_keepalives_count` 3, `tcp_user_timeout` 60 s), and
the server ends such a session after about a minute, within the grace period of 300
seconds. A core that waits for the lock answers `/healthz` with 503 and the start and the
last activity of the session that holds it, and logs that session with its client address
at once and then every minute.

The load balancer checks `/livez`, not `/healthz`. `/livez` answers 200 while the core
makes progress, also while it starts, waits for the writer lock or connects again after a
restart or a failover of the database; it answers 503 when the core made no progress for 2
minutes. `/healthz` is the readiness and answers 503 in those times, so a check of
`/healthz` would have the group replace a core that recovers by itself (issue #308). The
group keeps the health check type `ELB`: it replaces a core that exits or hangs. The last
step of the installer still needs `/healthz` to answer 200 from this machine.

The core reads its settings and the discovery document of Keycloak only when it starts, and
stops when one of them is missing. Phase 2 therefore comes after step 5, and the auto
scaling group depends on the Keycloak service, the DNS names, the listener rules and every
parameter. A new runner digest changes `CLANKER_AWS_RUNNER`: the core reads it at its next
start. A new image of the core replaces the instance.

## Rights of the role that applies the stack

The role needs the services of the stack (EC2, Elastic Load Balancing, ACM, Route 53, RDS
with its parameter groups, KMS, Systems Manager, ECS, ECR, CloudWatch Logs, the alarms of
CloudWatch, Auto Scaling) and these IAM actions:
`iam:CreateRole`, `iam:GetRole`, `iam:TagRole`, `iam:DeleteRole`, `iam:PutRolePolicy`,
`iam:GetRolePolicy`, `iam:DeleteRolePolicy`, `iam:ListRolePolicies`,
`iam:ListAttachedRolePolicies`, `iam:ListInstanceProfilesForRole`,
`iam:CreateInstanceProfile`, `iam:GetInstanceProfile`, `iam:TagInstanceProfile`,
`iam:AddRoleToInstanceProfile`, `iam:RemoveRoleFromInstanceProfile`,
`iam:DeleteInstanceProfile` and `iam:PassRole` for the three roles. The data source
`aws_iam_session_context` calls `iam:GetRole` for the role of the session.

The wizard and the installer make their own calls (the survey, the preflight, the checks,
the watch above and the image of the core below) with the AWS SDK for Go, and need no AWS
command line (#220). Each SDK call is the API operation of the AWS command line call that
it replaced, so the session needs the same rights as before. Before phase 2 the installer
reads the database with `rds:DescribeDBInstances`, restarts it once with
`rds:RebootDBInstance` when its parameter group waits for a restart, and before an upgrade
takes a snapshot with `rds:CreateDBSnapshot` and `rds:AddTagsToResource`, reads the
snapshots with `rds:DescribeDBSnapshots` and deletes the older ones with
`rds:DeleteDBSnapshot`. The removal takes the final snapshot with the same actions and turns
off the deletion protection with `rds:ModifyDBInstance`. The restore drill needs the
actions in "Backups, snapshots and restore".

The installer makes the image of the core outside the stack, with the same session. From
the disk image of a release it calls `ebs:StartSnapshot`, `ebs:PutSnapshotBlock`,
`ebs:CompleteSnapshot`, `ec2:DescribeSnapshots`, `ec2:RegisterImage` and `ec2:CreateTags`
(the tags of the snapshot and of the image when they are made), and `ec2:DeleteSnapshot` for
an upload that did not finish. It looks for the image with `ec2:DescribeImages`. The last
step of each run and the removal call `ec2:DeregisterImage` and `ec2:DeleteSnapshot` on the
images of the environment and their snapshots, which carry the tag `clanker_env = <env>`:
a role that an organization limits can allow both only with that resource tag. The
lifecycle policies of the repositories need `ecr:PutLifecyclePolicy`,
`ecr:GetLifecyclePolicy` and `ecr:DeleteLifecyclePolicy`. `ops` calls the same EBS and
EC2 actions. No S3 bucket and no `vmimport` role are needed.

## Cost for one week

On-demand list prices, 168 hours, no tax. The load balancer and Fargate prices are from the
examples of their price pages, which use US East (N. Virginia). The pages did not show
US West (Oregon) prices, so those two rows are not confirmed for Oregon.

| Item | Size | USD each hour | USD for one week | Source |
|---|---|---|---|---|
| Core | `t4g.small` | 0.0168 | 2.82 | `internal/setup/plan.go`, Oregon, read 2026-11-18 |
| Database, test | `db.t4g.micro`, one zone | 0.016 | 2.69 | Same |
| Database, production | `db.t4g.small`, one zone, instead of the row above | 0.032 | 5.38 | AWS price list of Oregon, read 2026-12-02 |
| Database, production with Multi-AZ | `db.t4g.small`, two zones, instead of the rows above | 0.065 | 10.92 | Same, and the storage costs twice as much |
| Database storage | 20 GiB gp3, growing up to 100 GiB | | 0.53, at most 2.65 | 0.115 USD per GiB-month, AWS price list of Oregon, read 2026-12-02 |
| Load balancer | ALB hours | 0.0225 | 3.78 | ELB price page, N. Virginia |
| Load balancer capacity | Low traffic, about 0.1 LCU | 0.0008 | about 0.13 | 0.008 USD per LCU-hour, N. Virginia |
| Keycloak | Fargate ARM64, 1 vCPU, 2 GiB | 0.0395 | 6.64 | 0.03238 per vCPU-hour, 0.00356 per GB-hour, N. Virginia |
| Runner tasks | 20 jobs of 10 minutes | | about 0.13 | Same Fargate prices |
| KMS key | 1 key | | 0.23 | 1 USD a month, hourly; no charge while it waits for deletion |
| Snapshots of upgrades | Up to 3 manual snapshots | | free up to the size of the database, then 0.095 USD per GiB-month | AWS price list of Oregon, read 2026-12-02 |
| NAT gateway processing | About 10 GB of image downloads | | about 0.45 | 0.045 USD per GB, not confirmed |
| Logs, ECR storage, standard parameters, ACM certificate, alias queries | Small | | under 0.20 | Not confirmed |
| **Total**, test | | | **about 17.60** | |

Keycloak is the largest item. The load balancer, Keycloak and the database cost the same
with no traffic.

## Teardown

`clanker uninstall --cloud aws` does these steps and checks each one. It first sets the
auto scaling group of the core to no instance, so that the core starts no runner task. Then
it takes the final snapshot of the database, unless the person chose none. After the layers
it turns off the deletion protection of the database, and after the destroy it deletes the
snapshots of upgrades. By hand:

1. Stop the runner tasks that still run in the cluster. A cluster with a running task
   cannot be deleted.
2. `clanker destroy --cloud aws --env <env_name> --profile <profile> --region <region>
   --broker-principal <core_role_arn>` removes the layers above `00-bootstrap` that have
   resources, then `00-bootstrap`. Around `40-platform` it ends the pods that still mount
   the claim of a pack and waits until the load balancers and the volumes that the cluster
   made are gone (`platform/stacks/aws/README.md`, "The removal"). Its agent roles trust
   the role of the core, so they go before this stack.
3. Turn off the deletion protection of `clanker-<env>-core`, and take a manual snapshot
   first when the data should stay. `tofu destroy` here, with the same inputs (the
   installer plans the destroy and applies the plan after the guard). It terminates the
   instance, stops Keycloak, deletes the database without a final snapshot and with its
   automatic backups, deletes the
   two repositories with their images, the parameters (with `CLANKER_AWS_BOOTSTRAP`), the
   log groups, the certificate, its validation records and the alias records, and schedules
   the deletion of the key (7 days).
4. Delete what is outside the state: the images of the core and their snapshots, a
   snapshot of an upload that did not finish, a snapshot of an image that the last step of
   a run deregistered and AWS did not delete then (`pruned_snapshots` of `install.json`),
   and the task definitions of the two families.
   `tofu destroy` only deregisters a task definition, which stays `INACTIVE`:
   `aws ecs delete-task-definitions --task-definitions <ARN of each revision>`.
5. Prove that nothing is left: the tagging API with the tag `clanker_env = <env>`, and lists
   of what it does not find: the IAM roles, policies and instance profiles
   `clanker-<env>-*`, and the roles and policies under `/clanker/` and
   `/clanker-workload/` with the tag of the environment; the task definitions
   `clanker-<env>-*`; the images and snapshots by the tag and by the name
   `clanker-<env>-*`; the log groups `/clanker/<env>/` and `/aws/eks/clanker-<env>/`; the
   parameters below `/src/<env>`; the repositories; the alias `alias/clanker-<env>-settings`
   (its key waits for deletion); the records `src-<env>*` in the zone; the buckets; and in the
   VPC the security groups, network interfaces, load balancers and target groups that EKS,
   its VPC CNI and the service controller leave for the cluster `clanker-<env>`.
   `clanker uninstall` prints each part that is left and exits with an error.

## What is validated and what is not

Validated:

- `tofu fmt -check`, `tofu init -backend=false`, `tofu validate`.
- `tofu test` with mock providers (`tests/home.tftest.hcl`): phase 1 and phase 2, the internal
  load balancer with TLS, no IP address in any output, parameter or Keycloak variable, the
  principals of the key policy, the statements of the role of the core, no task role, the
  value of `CLANKER_AWS_RUNNER` and of `CLANKER_AWS_LAYER_VARIABLES`, the repository of the
  application, the parameter of the model key, the parameter of `t3_approvers` and the plan
  failure for a value that is not 1 or 2, the tags of the launch template, the group that
  keeps a version of the launch template given in `core_launch_template_version` while the
  template changes, and takes the latest version without it, the signing
  key of a known Ed25519 key, the database, its parameter group, its storage growth, its
  class and the plan failure for a class that is not offered, the statement timeout in the
  URL, the four alarms without an action, 7 days of backups with deletion protection, the
  input for longer backups and the plan failure for fewer than 7 days, the standby in a
  second zone of `database_multi_az`, the settings that let
  a destroy remove
  everything, the plan failure for a realm variable that the container does not get, the
  lifecycle policies of the two repositories with and without `runner_image_tag`, a
  `runner_releases_kept` of 8, and the plan failures for fewer than 2 releases and for a
  runner tag that is not a release. The three settings that the core writes itself: their
  parameters with the placeholder, and that the write and the encryption of the core, in its
  policy and in the key policy, name those three parameters and no wildcard. A wildcard in
  place of the three names fails two runs.
- `internal/setup/stack`: the names of the settings that the core writes, and the
  placeholder, are those of `internal/ownsettings`, and the stack ignores later changes of
  their values.
- `tofu test` with the real AWS provider (`tests/upgrade.tftest.hcl`), which reaches no AWS
  API: fake keys, no check of them, every endpoint a closed port of this machine, fixed
  values for the data sources and for every resource except the database and its
  parameter group, and plans without a refresh. A first run gives the database the values
  of an instance that runs, with the default parameter group of RDS; the next runs plan the
  move to its own group, to the class of production, to longer backups and to a standby in
  a second zone, and fail when the provider would replace the database. A mock provider
  cannot show a replacement. On 2026-12-02 the same harness also planned the old block of
  the database (fixed storage, one day of backups, no deletion protection, one zone) to the
  new one as an update in place.
- The conversion of the signing key with 300 keys of the real `tls` provider, each checked
  with Go `crypto/ed25519`.
- `keycloak-start.sh` in the pinned Keycloak image with Docker: it stops on a missing or
  empty variable, and imports the realm with the values when all are set.
- The same image with the environment of the task definition (an `https://` name and
  `KC_PROXY_HEADERS=xforwarded`): a health check over plain HTTP without forwarded headers
  gets the discovery document with the `https://` issuer, and a request with
  `X-Forwarded-Proto: https` gets the login form from a tailnet address and from a public
  address.

Not done: no `tofu plan` and no `tofu apply` against AWS. Key policy, IAM conditions, the
availability of PostgreSQL 18 on `db.t4g.micro` in the region, service quotas and the tag
rules of the organization are not tested. The parameter group, its restart and the alarms
ran only against the stand-ins. The copy of the release images ran only between
registries in memory in the tests of `internal/setup`, never from `ghcr.io` or into ECR, and
no release with images exists yet. The removal of old images of the core ran only against
the stand-in of EC2 (`internal/setup/awstest`), with images of another environment, without
the tag, of another owner and with another name, a downgrade and failed calls. ECR has not
checked the lifecycle policies: OpenTofu applies them, and ECR validates a policy when it
gets it.
