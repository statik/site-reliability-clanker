# The scope of the agent roles: the account is shared, so the agent roles of one environment
# may not change, delete or read the data of resources of another team or environment. A mock
# provider cannot render a policy document, so these runs check the statements that the
# documents render into JSON. scripts/verify/aws-emulator-scope.sh checks the rendered
# policies against AWS Emulator.

mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "000000000000" }
  }

  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }

  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }

  mock_resource "aws_iam_policy" {
    defaults = { arn = "arn:aws:iam::000000000000:policy/test-policy" }
  }

  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::000000000000:role/clanker/test-role" }
  }
}

variables {
  env_name            = "test-env"
  broker_principal    = "arn:aws:iam::000000000000:role/test-broker"
  applier_layers      = ["10-network", "20-cluster", "30-data", "40-platform", "50-app"]
  state_bucket_arn    = "arn:aws:s3:::clanker-test-env-state-000000000000"
  evidence_bucket_arn = "arn:aws:s3:::clanker-test-env-evidence-000000000000"
}

run "every_agent_role_gets_the_three_scope_policies" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = toset(keys(aws_iam_role_policy_attachment.scope)) == toset(flatten([
      for role in [
        "observer", "planner", "debugger", "runbook", "applier-10-network",
        "applier-20-cluster", "applier-30-data", "applier-40-platform", "applier-50-app",
      ] : ["${role}/names", "${role}/tags", "${role}/hosts"]
    ]))
    error_message = "Each agent role must have the scope, scope-tags and scope-hosts policies."
  }

  assert {
    condition = (
      aws_iam_policy.scope["names"].policy == data.aws_iam_policy_document.scope.json &&
      aws_iam_policy.scope["tags"].policy == data.aws_iam_policy_document.scope_tags.json &&
      aws_iam_policy.scope["hosts"].policy == data.aws_iam_policy_document.scope_hosts.json
    )
    error_message = "The scope policies must be the rendered scope documents."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      s.sid == "NoBoundaryEdit" && toset(s.resources) == toset([
        "arn:aws:iam::000000000000:policy/clanker-test-env-boundary",
        "arn:aws:iam::000000000000:policy/clanker-test-env-scope",
        "arn:aws:iam::000000000000:policy/clanker-test-env-scope-tags",
        "arn:aws:iam::000000000000:policy/clanker-test-env-scope-hosts",
        "arn:aws:iam::000000000000:policy/clanker-test-env-scope-workload",
      ])
    ])
    error_message = "No agent role may edit the boundary or a scope policy."
  }
}

run "names_and_paths_keep_the_roles_in_their_environment" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "BucketsOfThisEnvironmentOnly" && s.effect == "Deny" &&
      toset(s.actions) == toset(["s3:*"]) && toset(s.not_resources) == toset([
        "arn:aws:s3:::clanker-test-env-state-000000000000",
        "arn:aws:s3:::clanker-test-env-state-000000000000/*",
        "arn:aws:s3:::clanker-test-env-evidence-000000000000",
        "arn:aws:s3:::clanker-test-env-evidence-000000000000/*",
        "arn:aws:s3:::clanker-test-env-backup-000000000000",
        "arn:aws:s3:::clanker-test-env-backup-000000000000/*",
      ])
    ])
    error_message = "S3 must be denied on every bucket but the state, evidence and backup buckets."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "IamChangesOnlyToTheWorkloadRolesOfThisEnvironment" && s.effect == "Deny" &&
      contains(s.actions, "iam:Create*") && contains(s.actions, "iam:Pass*") &&
      contains(s.actions, "iam:Attach*") && toset(s.not_resources) == toset([
        "arn:aws:iam::000000000000:role/clanker-workload/test-env/*",
        "arn:aws:iam::000000000000:instance-profile/clanker-workload/test-env/*",
        "arn:aws:iam::000000000000:role/aws-service-role/*",
      ])
    ])
    error_message = "IAM changes must be denied outside the workload roles and profiles."
  }

  assert {
    condition     = output.workload_role_path == "/clanker-workload/test-env/"
    error_message = "20-cluster must create its roles below a path of this environment."
  }

  # The ARNs of the cluster of this environment: cluster/<name> and cluster/<name>/*, which EKS
  # checks for UpdateClusterConfig on an existing cluster (probed live, #398), and the path
  # ARNs of the add-on calls (#300, #301).
  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "ClusterOfThisEnvironmentOnly" && s.effect == "Deny" &&
      contains(s.actions, "eks:Create*") && contains(s.actions, "eks:Tag*") &&
      contains(s.actions, "eks:Delete*") && contains(s.actions, "eks:Update*") &&
      toset(s.not_resources) == toset([
        "arn:aws:eks:*:000000000000:cluster/clanker-test-env",
        "arn:aws:eks:*:000000000000:cluster/clanker-test-env/*",
        "arn:aws:eks:*:000000000000:access-entry/clanker-test-env/*",
        "arn:aws:eks:*:000000000000:addon/clanker-test-env/*",
        "arn:aws:eks:*:000000000000:fargateprofile/clanker-test-env/*",
        "arn:aws:eks:*:000000000000:identityproviderconfig/clanker-test-env/*",
        "arn:aws:eks:*:000000000000:nodegroup/clanker-test-env/*",
        "arn:aws:eks:*:000000000000:podidentityassociation/clanker-test-env/*",
        "arn:aws:eks:*:000000000000:/createaddon",
        "arn:aws:eks:*:000000000000:/clusters/clanker-test-env/addons/*",
      ])
    ])
    error_message = "EKS changes must be denied outside the cluster clanker-<env>."
  }

  # A * of a pattern matches any run of characters here, as in the offline check: at least as
  # wide as IAM. The cluster of this environment and what is below it pass.
  assert {
    condition = alltrue([
      for arn in [
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env",
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env/x",
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env/a/b",
        "arn:aws:eks:us-east-1:000000000000:/clusters/clanker-test-env/addons/aws-efs-csi-driver",
        ] : anytrue([
          for pattern in flatten([
            for s in data.aws_iam_policy_document.scope.statement : s.not_resources
            if s.sid == "ClusterOfThisEnvironmentOnly"
          ]) : can(regex("^${replace(replace(pattern, ".", "\\."), "*", ".*")}$", arn))
      ])
    ])
    error_message = "The cluster clanker-<env> and what is below it must pass the scope."
  }

  # No other cluster passes: not that of another environment, of a name that starts with the
  # name of this cluster (the home stack names its resources clanker-<env>-<part>), or of
  # another account. No path without a cluster passes.
  assert {
    condition = !anytrue(flatten([
      for arn in [
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-other-env",
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-other-env/x",
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env2",
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env2/x",
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env-core",
        "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env-core/x",
        "arn:aws:eks:us-east-1:000000000000:cluster/other/clanker-test-env/x",
        "arn:aws:eks:us-east-1:111111111111:cluster/clanker-test-env",
        "arn:aws:eks:us-east-1:111111111111:cluster/clanker-test-env/x",
        "arn:aws:eks:us-east-1:000000000000:/clusters/clanker-test-env",
        "arn:aws:eks:us-east-1:000000000000:/clusters/clanker-test-env/update-config",
        "arn:aws:eks:us-east-1:000000000000:/clusters/clanker-other-env/addons/x",
        "arn:aws:eks:us-east-1:000000000000:/updateclusterconfig",
        "arn:aws:eks:us-east-1:000000000000:/updateaddon",
        ] : [
        for pattern in flatten([
          for s in data.aws_iam_policy_document.scope.statement : s.not_resources
          if s.sid == "ClusterOfThisEnvironmentOnly"
        ]) : can(regex("^${replace(replace(pattern, ".", "\\."), "*", ".*")}$", arn))
      ]
    ]))
    error_message = "No other cluster, and no path without a cluster, may pass the scope."
  }

  # A path ARN that names no cluster lets a call on any cluster pass this statement. Only
  # :/createaddon, which a live apply needed (#300), may name none.
  assert {
    condition = [
      for pattern in flatten([
        for s in data.aws_iam_policy_document.scope.statement : s.not_resources
        if s.sid == "ClusterOfThisEnvironmentOnly"
      ]) : pattern
      if strcontains(pattern, ":/") &&
      !startswith(pattern, "arn:aws:eks:*:000000000000:/clusters/clanker-test-env/")
    ] == ["arn:aws:eks:*:000000000000:/createaddon"]
    error_message = "Each path ARN of the scope but :/createaddon must name the cluster."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "DatabaseOfThisEnvironmentOnly" && s.effect == "Deny" &&
      contains(s.actions, "rds:Modify*") && contains(s.actions, "rds:Delete*") &&
      toset(s.not_resources) == toset([
        "arn:aws:rds:*:000000000000:db:clanker-test-env",
        "arn:aws:rds:*:000000000000:subgrp:clanker-test-env",
        "arn:aws:rds:*:000000000000:pg:default.*",
        "arn:aws:rds:*:000000000000:og:default:*",
      ])
    ])
    error_message = "RDS changes must be denied outside the database clanker-<env>."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "LogsOfThisEnvironmentOnly" && s.effect == "Deny" &&
      contains(s.actions, "logs:FilterLogEvents") && contains(s.actions, "logs:Get*") &&
      toset(s.not_resources) == toset([
        "arn:aws:logs:*:000000000000:log-group:/aws/eks/clanker-test-env/*",
        "arn:aws:logs:*:000000000000:log-group:/aws/rds/instance/clanker-test-env/*",
      ])
    ])
    error_message = "Log events must be denied outside the log groups of this environment."
  }

  # A name pattern that ends in a wildcard right after the name of the environment would match
  # a sibling environment, for example test-env-x.
  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.scope.statement : [
        for pattern in coalesce(s.not_resources, []) :
        !can(regex("clanker-test-env-?\\*", pattern))
      ]
    ]))
    error_message = "No pattern of the scope may also match a sibling environment."
  }
}

run "roles_carry_the_tag_and_keep_it" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "RolesCarryTheTagOfThisEnvironment" &&
      toset(s.actions) == toset(["iam:CreateRole"]) &&
      anytrue([
        for c in s.condition : c.test == "StringNotEquals" &&
        c.variable == "aws:RequestTag/clanker_env" && toset(c.values) == toset(["test-env"])
      ])
    ])
    error_message = "A role must carry the tag clanker_env of this environment when it is created."
  }

  assert {
    condition = alltrue([
      for doc in [data.aws_iam_policy_document.scope, data.aws_iam_policy_document.scope_tags] :
      anytrue([
        for s in doc.statement :
        s.effect == "Deny" && anytrue([
          for c in s.condition :
          c.variable == "aws:TagKeys" && toset(c.values) == toset(["clanker_env"])
          ]) && anytrue([
          for c in s.condition : c.test == "StringNotEquals" &&
          c.variable == "aws:RequestTag/clanker_env" && toset(c.values) == toset(["test-env"])
        ])
      ])
    ])
    error_message = "Each scope policy must refuse a tag clanker_env of another value, or its removal."
  }

  # AWS checks the tag action of a create with the tags of the request as the resource tags
  # of the new resource, so a rule on aws:ResourceTag/clanker_env refuses every tagged create.
  assert {
    condition = alltrue(flatten([
      for doc in [data.aws_iam_policy_document.scope, data.aws_iam_policy_document.scope_tags] : [
        for s in doc.statement : !(
          anytrue([for c in s.condition : c.variable == "aws:TagKeys"]) &&
          anytrue([for c in s.condition : c.variable == "aws:ResourceTag/clanker_env"])
        )
      ]
    ]))
    error_message = "A rule on the tag keys must not test the resource tag clanker_env."
  }
}

run "the_tag_decides_for_ec2_and_the_other_tagged_services" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope_tags.statement :
      s.sid == "Ec2ResourcesOfThisEnvironmentOnly" && s.effect == "Deny" &&
      contains(s.actions, "ec2:Terminate*") && contains(s.actions, "ec2:Authorize*") &&
      contains(s.actions, "ec2:CreateTags") && contains(s.actions, "ec2:GetConsoleOutput") &&
      contains(s.actions, "ec2:CreateVpcPeeringConnection") &&
      contains(s.actions, "ec2:CreateTrafficMirror*") &&
      toset(s.not_resources) == toset(["arn:aws:ec2:*:*:security-group-rule/*"]) &&
      toset([
        for c in s.condition : "${c.test} ${c.variable} ${join(",", sort(c.values))}"
        ]) == toset([
        "StringNotEquals aws:ResourceTag/clanker_env test-env",
        "StringNotEquals aws:ResourceTag/aws:eks:cluster-name clanker-test-env",
        "Null ec2:CreateAction true",
        "BoolIfExists aws:ViaAWSService false",
      ])
    ])
    error_message = "EC2 changes must be denied on resources without the tag of this environment."
  }

  # Each create of the layers must carry the tag, tested on the ARN of the new resource only.
  assert {
    condition = alltrue([
      for create in [
        "ec2:CreateVpc vpc", "ec2:CreateSubnet subnet", "ec2:CreateSecurityGroup security-group",
        "ec2:CreateRouteTable route-table", "ec2:CreateInternetGateway internet-gateway",
        "ec2:AllocateAddress elastic-ip", "ec2:CreateNatGateway natgateway",
        "ec2:CreateLaunchTemplate launch-template", "ec2:RunInstances instance",
        "ec2:CreateNetworkInterface network-interface",
        ] : anytrue([
          for s in data.aws_iam_policy_document.scope_tags.statement :
          s.effect == "Deny" && contains(s.actions, split(" ", create)[0]) &&
          contains(s.resources, "arn:aws:ec2:*:000000000000:${split(" ", create)[1]}/*") &&
          anytrue([
            for c in s.condition : c.test == "StringNotEquals" &&
            c.variable == "aws:RequestTag/clanker_env" && toset(c.values) == toset(["test-env"])
          ])
      ])
    ])
    error_message = "Each create of the layers must carry the tag clanker_env of this environment."
  }

  # A create names existing resources too, for example the VPC of a new subnet. The test of
  # the tag must not reach them, so no statement may name a kind that one of its creates
  # names as an existing resource, and none may name every resource.
  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.scope_tags.statement : concat(
        [!contains(coalesce(s.resources, []), "*")],
        [
          for named in [
            ["ec2:CreateSubnet", "vpc"], ["ec2:CreateSecurityGroup", "vpc"],
            ["ec2:CreateRouteTable", "vpc"], ["ec2:CreateNatGateway", "elastic-ip"],
            ["ec2:CreateNatGateway", "subnet"], ["ec2:CreateNetworkInterface", "subnet"],
            ["ec2:CreateNetworkInterface", "security-group"], ["ec2:RunInstances", "subnet"],
            ["ec2:RunInstances", "security-group"], ["ec2:RunInstances", "launch-template"],
            ["ec2:RunInstances", "key-pair"], ["ec2:RunInstances", "network-interface"],
            ] : !(contains(s.actions, named[0]) &&
          contains(s.resources, "arn:aws:ec2:*:000000000000:${named[1]}/*"))
        ],
      ) if anytrue([for c in s.condition : c.variable == "aws:RequestTag/clanker_env"]) &&
      !anytrue([for c in s.condition : c.variable == "aws:TagKeys"])
    ]))
    error_message = "The tag on create must be tested on the new resource only."
  }

  # These calls carry no tags, so a rule that asks for the tag on them would stop the layers.
  # The rule on the tag keys (TheTagOfTheEnvironmentStays) tests the request tag only when the
  # call names the key clanker_env, so it asks nothing of a call without tags.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.scope_tags.statement : alltrue([
        for action in ["ec2:CreateRoute", "ec2:CreateTags", "ec2:CreateLaunchTemplateVersion"] :
        !contains(s.actions, action)
      ]) if anytrue([for c in s.condition : c.variable == "aws:RequestTag/clanker_env"]) &&
      !anytrue([for c in s.condition : c.variable == "aws:TagKeys"])
    ])
    error_message = "The tag on create must not be asked of a call that cannot carry tags."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope_tags.statement :
      contains(s.actions, "elasticfilesystem:CreateFileSystem") && anytrue([
        for c in s.condition : c.variable == "aws:RequestTag/clanker_env"
      ])
    ])
    error_message = "A new EFS file system must carry the tag clanker_env of this environment."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope_tags.statement :
      s.sid == "OtherResourcesOfThisEnvironmentOnly" && s.effect == "Deny" &&
      contains(s.actions, "elasticloadbalancing:Delete*") &&
      contains(s.actions, "autoscaling:Update*") && contains(s.actions, "ecr:BatchGetImage") &&
      contains(s.actions, "elasticfilesystem:Delete*") &&
      !contains(s.actions, "elasticfilesystem:CreateFileSystem")
    ])
    error_message = "ELB, Auto Scaling, ECR and EFS changes must need the tag of this environment."
  }
}

# The roles of 20-cluster: EKS and EKS Auth only on the cluster of this environment and what is
# below it (#356). The policy has no other statement until a live run shows the calls of the
# VPC CNI, EKS and the controllers.
run "the_roles_of_the_cluster_keep_to_its_cluster" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = (
      length(data.aws_iam_policy_document.scope_workload.statement) == 1 &&
      anytrue([
        for s in data.aws_iam_policy_document.scope_workload.statement :
        s.sid == "TheClusterOfThisEnvironmentOnly" && s.effect == "Deny" &&
        toset(s.actions) == toset(["eks:*", "eks-auth:*"]) &&
        length(coalesce(s.condition, [])) == 0 &&
        toset(s.not_resources) == toset([
          "arn:aws:eks:*:000000000000:cluster/clanker-test-env",
          "arn:aws:eks:*:000000000000:cluster/clanker-test-env/*",
        ])
      ])
    )
    error_message = "The roles of the cluster must keep EKS and EKS Auth to cluster/clanker-<env>."
  }

  assert {
    condition = (
      aws_iam_policy.scope_workload.name == "clanker-test-env-scope-workload" &&
      aws_iam_policy.scope_workload.policy == data.aws_iam_policy_document.scope_workload.json
    )
    error_message = "20-cluster attaches clanker-<env>-scope-workload: the name must not change."
  }
}

run "secrets_and_keys" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "TheDatabaseSecretOfThisEnvironmentOnly" &&
      contains(s.actions, "secretsmanager:GetSecretValue") && anytrue([
        for c in s.condition : c.test == "StringNotLike" &&
        c.variable == "aws:ResourceTag/aws:rds:primaryDBInstanceArn" &&
        toset(c.values) == toset(["arn:aws:rds:*:000000000000:db:clanker-test-env"])
      ])
    ])
    error_message = "Only the admin secret of the database of this environment may be read."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope.statement :
      s.sid == "KeysOnlyThroughAnAwsService" && contains(s.actions, "kms:Decrypt") &&
      contains(s.actions, "kms:Schedule*") && anytrue([
        for c in s.condition :
        c.variable == "aws:ViaAWSService" && toset(c.values) == toset(["false"])
      ])
    ])
    error_message = "An agent role may use or change a key only through an AWS service."
  }
}

run "the_planner_reads_configuration_and_the_state_only" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.planner.statement : [
        for action in s.actions : !contains(["s3:*", "ssm:*", "*"], action) &&
        !startswith(action, "logs:") && !startswith(action, "dynamodb:") &&
        !startswith(action, "sqs:")
      ]
    ]))
    error_message = "The planner must not read log events, queues or tables."
  }

  # Of the parameters, the planner reads the database password of a host, which is in the
  # state of 40-platform, and the image of Ubuntu. The values of a person stay closed.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.planner.statement :
      toset(s.resources) == toset([
        "arn:aws:ssm:*:000000000000:parameter/clanker-host/test-env/*/database-password",
        "arn:aws:ssm:*::parameter/aws/service/canonical/ubuntu/server/*",
      ]) if contains(s.actions, "ssm:GetParameter")
    ])
    error_message = "The planner may read only host database passwords and the Ubuntu image."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.planner.statement :
      toset(s.resources) == toset(["arn:aws:s3:::clanker-test-env-state-000000000000/test-env/*"])
      if contains(s.actions, "s3:GetObject")
    ])
    error_message = "The planner may read objects only in the state of this environment."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.planner.statement :
      length(coalesce(s.condition, [])) == 1 &&
      one(s.condition).variable == "aws:ResourceTag/aws:rds:primaryDBInstanceArn"
      if contains(s.actions, "secretsmanager:GetSecretValue")
    ])
    error_message = "The planner may read only the admin secret of the database of the environment."
  }

  # s3:Get* on a bucket ARN reads its configuration: an object is bucket/key.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.planner.statement : alltrue([
        for arn in s.resources : !endswith(arn, "/*")
      ]) if contains(s.actions, "s3:Get*")
    ])
    error_message = "s3:Get* of the planner must name buckets, not objects."
  }
}

run "applier_20_cluster_attaches_only_the_policies_of_the_cluster" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.layer_20_cluster.statement :
      toset(s.actions) == toset(["iam:AttachRolePolicy"]) &&
      toset(s.resources) == toset(["arn:aws:iam::000000000000:role/clanker-workload/test-env/*"]) &&
      anytrue([
        for c in s.condition : c.test == "ArnEquals" && c.variable == "iam:PolicyARN" &&
        toset(c.values) == toset([
          "arn:aws:iam::aws:policy/AmazonEKSClusterPolicy",
          "arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy",
          "arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy",
          "arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryPullOnly",
          "arn:aws:iam::aws:policy/service-role/AmazonEFSCSIDriverPolicy",
          "arn:aws:iam::000000000000:policy/clanker-test-env-scope-workload",
        ])
      ])
    ])
    error_message = "applier-20-cluster may attach only the policies of the cluster and its scope."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.layer_20_cluster.statement :
      length(coalesce(s.condition, [])) > 0 if contains(s.actions, "iam:AttachRolePolicy")
    ])
    error_message = "applier-20-cluster may not attach a policy without a condition."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      s.sid == "NoSessionsOnHosts" && s.effect == "Deny" &&
      toset(s.actions) == toset(["ssm:ResumeSession", "ssm:StartSession"])
    ])
    error_message = "No role with the boundary may open a session on a host."
  }
}

# Before EKS creates a node group, it checks with the rights of the caller that its
# service-linked role exists. Each applier may read the service-linked roles that its layer
# may create, by full ARN, and may change none of them. The patterns of a policy are globs:
# these runs turn each one into a regular expression to test it against an action or an ARN.
run "appliers_read_only_the_service_linked_roles_of_their_layer" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  # The resources on which each applier may call iam:GetRole, also through a wildcard action.
  assert {
    condition = alltrue([
      for layer in [
        { doc = data.aws_iam_policy_document.layer_10_network, arns = [] },
        {
          doc = data.aws_iam_policy_document.layer_20_cluster
          arns = concat(["arn:aws:iam::000000000000:role/clanker-workload/test-env/*"], [
            for role in [
              "eks.amazonaws.com/AWSServiceRoleForAmazonEKS",
              "eks-nodegroup.amazonaws.com/AWSServiceRoleForAmazonEKSNodegroup",
              "autoscaling.amazonaws.com/AWSServiceRoleForAutoScaling",
            ] : "arn:aws:iam::000000000000:role/aws-service-role/${role}"
          ])
        },
        {
          doc = data.aws_iam_policy_document.layer_30_data
          arns = [
            for role in [
              "rds.amazonaws.com/AWSServiceRoleForRDS",
              "elasticfilesystem.amazonaws.com/AWSServiceRoleForAmazonElasticFileSystem",
            ] : "arn:aws:iam::000000000000:role/aws-service-role/${role}"
          ]
        },
        {
          doc  = data.aws_iam_policy_document.layer_40_platform
          arns = ["arn:aws:iam::000000000000:role/clanker-workload/test-env/*"]
        },
        { doc = data.aws_iam_policy_document.layer_50_app, arns = [] },
        ] : toset(flatten([
          for s in layer.doc.statement : [
            for arn in coalesce(s.resources, ["NotResource"]) : arn
            ] if s.effect == "Allow" && anytrue([
              for a in coalesce(s.actions, ["*"]) :
              can(regex("^${replace(lower(a), "*", ".*")}$", "iam:getrole"))
          ])
      ])) == toset(layer.arns)
    ])
    error_message = "An applier may read only the service-linked roles that its layer may create."
  }

  # Each applier may create only the service-linked roles of the services of its layer.
  assert {
    condition = alltrue([
      for layer in [
        { doc = data.aws_iam_policy_document.layer_10_network, services = [] },
        {
          doc = data.aws_iam_policy_document.layer_20_cluster
          services = [
            "autoscaling.amazonaws.com", "eks.amazonaws.com", "eks-nodegroup.amazonaws.com",
          ]
        },
        {
          doc      = data.aws_iam_policy_document.layer_30_data
          services = ["elasticfilesystem.amazonaws.com", "rds.amazonaws.com"]
        },
        { doc = data.aws_iam_policy_document.layer_40_platform, services = [] },
        { doc = data.aws_iam_policy_document.layer_50_app, services = [] },
        ] : toset([
          for s in layer.doc.statement : join(" ", concat(sort(coalesce(s.resources, [])), [
            for c in coalesce(s.condition, []) :
            "${c.test} ${c.variable} ${join(",", sort(c.values))}"
            ])) if s.effect == "Allow" && anytrue([
            for a in coalesce(s.actions, ["*"]) :
            can(regex("^${replace(lower(a), "*", ".*")}$", "iam:createservicelinkedrole"))
          ])
          ]) == toset([
          for services in [layer.services] : join(" ", [
            "arn:aws:iam::000000000000:role/aws-service-role/*", "StringEquals",
            "iam:AWSServiceName", join(",", sort(services)),
          ]) if length(services) > 0
      ])
    ])
    error_message = "An applier may create only the service-linked roles of its layer."
  }

  # On a service-linked role, an applier may call no IAM action but CreateServiceLinkedRole
  # and GetRole. The statements on the resource * also read IAM policies.
  assert {
    condition = alltrue(flatten([
      for doc in [
        data.aws_iam_policy_document.layer_10_network,
        data.aws_iam_policy_document.layer_20_cluster,
        data.aws_iam_policy_document.layer_30_data,
        data.aws_iam_policy_document.layer_40_platform,
        data.aws_iam_policy_document.layer_50_app,
        ] : [
        for s in doc.statement : [
          for a in coalesce(s.actions, ["*"]) : contains([
            "iam:createservicelinkedrole", "iam:getpolicy", "iam:getpolicyversion", "iam:getrole",
          ], lower(a)) if startswith(lower(a), "iam:") ||
          can(regex("^${replace(lower(a), "*", ".*")}$", "iam:x"))
          ] if s.effect == "Allow" && (length(coalesce(s.not_resources, [])) > 0 || anytrue([
            for r in coalesce(s.resources, []) : anytrue([
              for role in [
                "eks-nodegroup.amazonaws.com/AWSServiceRoleForAmazonEKSNodegroup",
                "elasticloadbalancing.amazonaws.com/AWSServiceRoleForElasticLoadBalancing",
              ] :
              can(regex(
                "^${replace(replace(r, ".", "\\."), "*", ".*")}$",
                "arn:aws:iam::000000000000:role/aws-service-role/${role}",
              ))
            ])
        ]))
      ]
    ]))
    error_message = "An applier may change no service-linked role but by CreateServiceLinkedRole."
  }

  # The service-linked roles carry no tag clanker_env and are outside the path of the
  # environment. No Deny of the boundary or of the scope may reach iam:GetRole on them.
  assert {
    condition = alltrue(flatten([
      for doc in [
        data.aws_iam_policy_document.boundary,
        data.aws_iam_policy_document.scope,
        data.aws_iam_policy_document.scope_tags,
        ] : [
        for s in doc.statement : [
          for role in [
            "eks.amazonaws.com/AWSServiceRoleForAmazonEKS",
            "eks-nodegroup.amazonaws.com/AWSServiceRoleForAmazonEKSNodegroup",
            "autoscaling.amazonaws.com/AWSServiceRoleForAutoScaling",
            "rds.amazonaws.com/AWSServiceRoleForRDS",
            "elasticfilesystem.amazonaws.com/AWSServiceRoleForAmazonElasticFileSystem",
            ] : (
            length(coalesce(s.not_resources, [])) > 0
            ? anytrue([
              for r in s.not_resources : can(regex(
                "^${replace(replace(r, ".", "\\."), "*", ".*")}$",
                "arn:aws:iam::000000000000:role/aws-service-role/${role}",
              ))
            ])
            : !anytrue([
              for r in coalesce(s.resources, ["*"]) : can(regex(
                "^${replace(replace(r, ".", "\\."), "*", ".*")}$",
                "arn:aws:iam::000000000000:role/aws-service-role/${role}",
              ))
            ])
          )
          ] if s.effect == "Deny" && anytrue([
            for a in coalesce(s.actions, ["*"]) :
            can(regex("^${replace(lower(a), "*", ".*")}$", "iam:getrole"))
        ])
      ]
    ]))
    error_message = "No Deny of the boundary or of the scope may refuse iam:GetRole on these roles."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      s.effect == "Allow" && contains(s.resources, "*") && anytrue([
        for a in s.actions : can(regex("^${replace(lower(a), "*", ".*")}$", "iam:getrole"))
      ])
    ])
    error_message = "The boundary must allow iam:GetRole."
  }
}

# The hosts that a layer makes (docs/PACKS.md E.11): the documents, the commands, the
# parameters and the snapshots of the hosts of this environment, and the documents that each
# role may write or send.
run "the_hosts_of_this_environment_only" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope_hosts.statement :
      s.sid == "DocumentsOfThisEnvironmentOnly" && contains(s.actions, "ssm:SendCommand") &&
      contains(s.actions, "ssm:CreateDocument") && toset(s.not_resources) == toset([
        "arn:aws:ssm:*:000000000000:document/clanker-test-env-*",
        "arn:aws:ec2:*:000000000000:instance/*",
      ])
    ])
    error_message = "Documents and commands must stay with the documents of this environment."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope_hosts.statement :
      s.sid == "CommandsOnlyToHostsOfThisEnvironment" &&
      toset(s.resources) == toset(["arn:aws:ec2:*:000000000000:instance/*"]) && anytrue([
        for c in s.condition :
        c.test == "StringNotEquals" && c.variable == "aws:ResourceTag/clanker_env" &&
        toset(c.values) == toset(["test-env"])
      ])
    ])
    error_message = "A command may run only on an instance with the tag of this environment."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope_hosts.statement :
      s.sid == "ParametersOfThisEnvironmentOnly" && contains(s.actions, "ssm:PutParameter") &&
      contains(s.actions, "ssm:GetParameter") && toset(s.not_resources) == toset([
        "arn:aws:ssm:*:000000000000:parameter/clanker-host/test-env/*",
        "arn:aws:ssm:*::parameter/aws/service/canonical/ubuntu/server/*",
      ])
    ])
    error_message = "Parameters must stay below /clanker-host/<env>/, with the image of Ubuntu."
  }

  # CreateSnapshot names the volume and the new snapshot, which has no resource tags.
  assert {
    condition = (
      alltrue([
        for s in data.aws_iam_policy_document.scope_tags.statement :
        !contains(s.actions, "ec2:CreateSnapshot")
      ]) &&
      anytrue([
        for s in data.aws_iam_policy_document.scope_hosts.statement :
        s.sid == "SnapshotsOnlyOfVolumesOfThisEnvironment" &&
        toset(s.resources) == toset(["arn:aws:ec2:*:000000000000:volume/*"])
      ]) &&
      anytrue([
        for s in data.aws_iam_policy_document.scope_hosts.statement :
        s.sid == "NewSnapshotsCarryTheTagOfThisEnvironment" &&
        toset(s.resources) == toset(["arn:aws:ec2:*::snapshot/*"]) && anytrue([
          for c in s.condition : c.variable == "aws:RequestTag/clanker_env"
        ])
      ])
    )
    error_message = "A snapshot must be of a volume of this environment and carry its tag."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.scope_hosts.statement :
      s.sid == "NoCopyOrSharingOfSnapshotsAndImages" &&
      contains(s.actions, "ec2:ModifySnapshotAttribute") && toset(s.resources) == toset(["*"])
    ])
    error_message = "No agent role may copy or share a snapshot or an image."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.layer_50_app.statement :
      toset(s.resources) == toset(["arn:aws:ssm:*:000000000000:document/clanker-test-env-deploy-*"])
      if contains(s.actions, "ssm:CreateDocument")
    ])
    error_message = "applier-50-app may write only the deploy documents."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.layer_40_platform.statement :
      toset(s.resources) == toset(["arn:aws:ssm:*:000000000000:document/clanker-test-env-kit-*"])
      if contains(s.actions, "ssm:CreateDocument")
    ])
    error_message = "applier-40-platform may write only the fixed documents of the hosts."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.debugger.statement :
      toset(s.resources) == toset([
        "arn:aws:ssm:*:000000000000:document/clanker-test-env-kit-*-read",
        "arn:aws:ec2:*:000000000000:instance/*",
      ]) if contains(s.actions, "ssm:SendCommand")
    ])
    error_message = "The debugger may send only the read document of a host."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.layer_40_platform.statement :
      anytrue([
        for c in s.condition :
        c.variable == "iam:PassedToService" && toset(c.values) == toset(["ec2.amazonaws.com"])
      ]) if contains(s.actions, "iam:PassRole")
    ])
    error_message = "applier-40-platform may pass a workload role only to EC2."
  }
}

# The record of the applications of the packs: Route 53 only for the record *.<app_domain> in
# the zone of the installation, in the boundary and in the policy of applier-40-platform.
run "route_53_only_for_the_record_of_the_applications" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  variables {
    dns_zone_id = "Z00000000000TEST"
    app_domain  = "src-test-env.example.test"
  }

  # The boundary is also on the roles of the hosts, whose inline policies 40-platform writes.
  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      s.sid == "TheRecordOfTheApplicationsOnly" && s.effect == "Allow" &&
      toset(s.actions) == toset(["route53:ChangeResourceRecordSets"]) &&
      toset(s.resources) == toset(["arn:aws:route53:::hostedzone/Z00000000000TEST"]) &&
      anytrue([
        for c in s.condition :
        c.test == "ForAllValues:StringEquals" &&
        c.variable == "route53:ChangeResourceRecordSetsNormalizedRecordNames" &&
        toset(c.values) == toset(["\\052.src-test-env.example.test"])
      ]) &&
      anytrue([
        for c in s.condition :
        c.test == "Null" && c.variable == "route53:ChangeResourceRecordSetsNormalizedRecordNames" &&
        toset(c.values) == toset(["false"])
      ])
    ])
    error_message = "The boundary must allow changes of the zone only to the record \\052.<app_domain>."
  }

  # Every other statement of the boundary leaves Route 53 out.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      !anytrue([for a in s.actions : startswith(a, "route53:")]) ||
      s.sid == "TheRecordOfTheApplicationsOnly" ||
      (s.sid == "ReadTheZoneOfTheApplications" && toset(s.actions) == toset([
        "route53:GetChange", "route53:GetHostedZone", "route53:ListResourceRecordSets",
      ]))
    ])
    error_message = "The boundary may allow only the change of the record and the reads of the zone."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.layer_40_platform.statement :
      s.sid == "TheRecordOfTheApplications" && s.effect == "Allow" &&
      toset(s.resources) == toset(["arn:aws:route53:::hostedzone/Z00000000000TEST"]) &&
      anytrue([
        for c in s.condition :
        c.test == "ForAllValues:StringEquals" &&
        c.variable == "route53:ChangeResourceRecordSetsNormalizedRecordNames" &&
        toset(c.values) == toset(["\\052.src-test-env.example.test"])
      ]) &&
      anytrue([
        for c in s.condition :
        c.test == "ForAllValues:StringEquals" &&
        c.variable == "route53:ChangeResourceRecordSetsRecordTypes" &&
        toset(c.values) == toset(["A"])
      ])
    ])
    error_message = "applier-40-platform may change only the A record \\052.<app_domain>."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.planner.statement :
      s.sid == "ReadTheRecordOfTheApplications" &&
      toset(s.actions) == toset(["route53:GetHostedZone", "route53:ListResourceRecordSets"]) &&
      toset(s.resources) == toset(["arn:aws:route53:::hostedzone/Z00000000000TEST"])
    ])
    error_message = "The planner must read the zone of the record for the refresh of 40-platform."
  }

  # No other layer gets a right in Route 53.
  assert {
    condition = alltrue(flatten([
      for document in [
        data.aws_iam_policy_document.layer_10_network, data.aws_iam_policy_document.layer_20_cluster,
        data.aws_iam_policy_document.layer_30_data, data.aws_iam_policy_document.layer_50_app,
        data.aws_iam_policy_document.debugger, data.aws_iam_policy_document.runbook,
        data.aws_iam_policy_document.observer,
        ] : [
        for s in document.statement : !anytrue([for a in s.actions : startswith(a, "route53:")])
      ]
    ]))
    error_message = "Only the planner and applier-40-platform may call Route 53."
  }
}

run "no_route_53_without_a_zone" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  assert {
    condition = alltrue(flatten([
      for document in [
        data.aws_iam_policy_document.boundary, data.aws_iam_policy_document.planner,
        data.aws_iam_policy_document.layer_40_platform,
        ] : [
        for s in document.statement : !anytrue([for a in s.actions : startswith(a, "route53:")])
      ]
    ]))
    error_message = "Without dns_zone_id no role may call Route 53."
  }
}

run "a_zone_needs_the_domain_of_the_applications" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  variables {
    dns_zone_id = "Z00000000000TEST"
  }

  expect_failures = [var.app_domain]
}

run "the_domain_of_the_applications_is_in_lowercase" {
  command = plan

  module {
    source = "../../../modules/aws/agent-identities"
  }

  variables {
    dns_zone_id = "Z00000000000TEST"
    app_domain  = "SRC-test-env.Example.test"
  }

  expect_failures = [var.app_domain]
}
