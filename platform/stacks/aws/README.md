# AWS target

These six root modules implement `platform/CONTRACT.md` on AWS. Each directory is one OpenTofu
state. The state key is `<env_name>/<layer>.tfstate` in the bucket `state_location`.

Each root has the input `region`, which is not in the contract. The AWS provider and the
`terraform_remote_state` data sources need it. Some layers have more inputs that are not in
the contract. The next table lists them.

| Layer | Input | Meaning |
|---|---|---|
| `00-bootstrap` | `core_parameter_path` | Parameter Store path of the settings of the control plane. No agent role can read it. Default `/src` |
| `10-network` | `existing_network_id`, `existing_private_subnet_ids` | A VPC that exists and two or more of its private subnets, one in each zone. With them the layer makes no network and passes these IDs on. Empty: a new VPC |
| `10-network` | `image_registry` | Registry host and path prefix of the Paperboat images, for example the ECR registry that the installer makes. No default |
| `20-cluster` | `node_ami_type` | `AL2023_ARM_64_STANDARD` (default, Graviton) or `AL2023_x86_64_STANDARD`. `node_size` must have the same architecture. Its default is `t4g.medium` |
| `10-network` to `40-platform` | `required_tags` | Tags that the organization requires on what an account creates, for example through a service control policy that refuses a create without them. The installer finds them, and the core gives them to each layer. Do not write them into a file in this repository. See "The tags of the organization" |
| `20-cluster` | `operator_principal_arn` | IAM role of the operator. It becomes a cluster admin, so the operator can remove the environment with their own credentials. Empty: no entry |
| `20-cluster` | `cluster_api_cidrs`, `cluster_api_security_group_ids` | The paths to the private API server besides the address ranges of the VPC: the access ranges of the installation (`access_cidrs` of the home stack), and the security groups of the core, the runners and the router. The core gives both from `CLANKER_AWS_LAYER_VARIABLES`. Default `[]`. See "The API server". Do not write them into a file in this repository |
| `00-bootstrap`, `40-platform` | `dns_zone_id`, `app_domain` | The public Route 53 zone of the installation and the domain of the host names of the packs, `src-<env>.<zone>` (the host name of the dashboard). `40-platform` makes the alias record `*.<app_domain>` for the load balancer of Envoy, and `00-bootstrap` lets `applier-40-platform` change that record only. The installer gives both to `00-bootstrap`, and the core gives both to `40-platform` from `CLANKER_AWS_LAYER_VARIABLES`. Empty: no record, and an environment holds one pack. Do not write them into a file in this repository |

## What each layer creates

| Layer | Resources |
|---|---|
| `00-bootstrap` | S3 state bucket and S3 evidence bucket (versioned, encrypted, no public access, TLS only; with `ttl_hours` above 0 a destroy removes them with their objects). One permission boundary policy and three scope policies (`clanker-<env>-scope`, `clanker-<env>-scope-tags`, `clanker-<env>-scope-hosts`) that each agent role has, and the scope policy `clanker-<env>-scope-workload` that `20-cluster` attaches to the roles of the cluster. IAM roles `observer`, `planner`, `debugger`, `runbook` and `applier-<layer>` for layers 10 to 50 |
| `10-network` | VPC, one public and one private subnet in each of `zone_count` zones, internet gateway, one NAT gateway, route tables. With `existing_network_id`: nothing. The layer reads each subnet and stops the plan if a subnet is not in the VPC |
| `20-cluster` | EKS control plane, one managed node group (Amazon Linux 2023, arm64 on `t4g.medium` by default) with a launch template that gives each node a root disk of 20 GiB gp3, requires IMDSv2 with a hop limit of 1, names the cluster security group and tags each instance and volume, the EKS Pod Identity agent add-on, the EFS CSI driver add-on with its pod identity role, IAM roles for the cluster and the nodes, each with `clanker-<env>-scope-workload` of `00-bootstrap` (so `00-bootstrap` must apply first), EKS access entries for the agent roles and the operator, an API server with a private endpoint only, and rules on the cluster security group for port 443 from the address ranges of the VPC, the access ranges and the security groups of the core, the runners and the router (see "The API server") |
| `30-data` | RDS for PostgreSQL (`db.t4g.micro`, one zone, gp3, encrypted, private, admin password in Secrets Manager), a security group for the hosts of host packs whose members PostgreSQL admits, EFS file system with one mount target in each private subnet, `StorageClass` `efs-rwx`, a step that deletes the `StorageClass` `gp2` that EKS makes (see "The volumes"), S3 backup bucket (removed with its objects when `00-bootstrap` has a TTL) |
| `40-platform` | Calls `modules/shared/platform`. That module installs Envoy Gateway and the Gateway of the platform. The annotations from this root make the service controller of EKS create an internal Network Load Balancer for the Envoy `Service` (`clanker-envoy`), in the private subnets of `10-network`. `modules/aws/service-address` waits in the first apply until that `Service` has the DNS name of the load balancer, and reads it. A Job in the cluster makes the database and the role of the application in RDS. A `Role` gives the group `clanker-runbook` its rights in the application namespace, and a `RoleBinding` gives the group `clanker-debugger` the `ClusterRole` `view` there. With `dns_zone_id`: the alias record `*.<app_domain>` in that zone for the load balancer |
| `50-app` | Calls `modules/shared/app`, which installs the chart of an application pack. For a host pack it calls `modules/aws/host-app`: the Run Command document `clanker-<env>-deploy-<pack>`, `terraform_data.host_step["install"]`, which runs that document on the host with `clanker host run`, and `terraform_data.licence`, which runs its step `licence` after the install when the core gives a new revision of the inputs of the pack (`docs/PACKS.md` E.5, E.12) |

### The load balancer

The service controller of the AWS cloud provider, which runs in the EKS control plane, makes
the load balancer. `40-platform` sets these `Service` annotations:

- `service.beta.kubernetes.io/aws-load-balancer-type: nlb`: a Network Load Balancer, not a
  Classic Load Balancer.
- `service.beta.kubernetes.io/aws-load-balancer-internal: "true"`: internal, not
  internet-facing.
- `service.beta.kubernetes.io/aws-load-balancer-subnets`: the private subnets of `10-network`.
  With explicit subnets the controller needs no `kubernetes.io/role/*` tags on the subnets.
- `service.beta.kubernetes.io/aws-load-balancer-additional-resource-tags`: the default tags
  of the layer as `key=value` pairs. The controller calls AWS with the role of the cluster,
  so the provider default tags do not reach the load balancer. A key or a value of
  `required_tags` with a comma or an `=` sign would break this list, so `40-platform`
  refuses it.
- `service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled: "true"`:
  each node of the NLB sends to the Envoy nodes of all zones. The `Service` keeps
  `externalTrafficPolicy: Local`, so only a node with a ready Envoy pod passes the health
  check of the NLB, and Envoy sees the address of the client. Without cross-zone load
  balancing, a zone without a ready Envoy pod drops its part of the requests (#304). AWS
  charges inter-zone data for the requests that cross zones. `externalTrafficPolicy:
  Cluster` would also fix this, but it adds a hop through kube-proxy, which can cross
  zones too, and Envoy no longer sees the client.

`modules/shared/platform` runs two Envoy pods. A topology spread constraint on
`topology.kubernetes.io/zone` puts them in different zones when it can (`ScheduleAnyway`),
and a `PodDisruptionBudget` keeps one during a node drain. When one zone has no room, both
pods run in the other zone, and cross-zone load balancing still reaches them.

The AWS Load Balancer Controller is not installed. Its `aws-load-balancer-scheme` annotation
has no effect on this controller.

### The API server

The API server of the cluster has a private endpoint only (#398): `endpoint_public_access`
is false, `endpoint_private_access` is true, and the layer gives no public access ranges.
EKS keeps its default list of public ranges (`0.0.0.0/0`) in the cluster; the list does not
apply without the public endpoint. The private endpoint is a set of network interfaces of
EKS in the private subnets, with the description `Amazon EKS clanker-<env>`, behind the
cluster security group.

Who reaches it, on TCP 443, through rules of `20-cluster` on the cluster security group:

| Rule | Source | Callers |
|---|---|---|
| `api_from_network` | Each address range of the VPC | The runners (the `kubernetes` and `helm` providers of 30 to 50, debug sessions and runbooks with the kubeconfig of the broker), and a router in the VPC that brings people in |
| `api_from_group` | The security groups of the core and the runners, and of the router when the installation has one | The same callers, by group. The core itself calls the API server for nothing today: it gives the jobs their kubeconfig, and the collector in the cluster sends its data to the core |
| `api_from_range` | Each access range of the installation that is not a range of the VPC | A person whose path ends outside the VPC: a VPN, a peering or a transit gateway |

These are the paths that the internal load balancer of the home stack admits. A person's
machine needs one for `clanker uninstall` and `clanker destroy --cloud aws`: the steps
around `40-platform` (#191) and the destroy of `40-platform` and `50-app` call the API
server from that machine. Both commands test the path first (`CheckClusterReach` in
`internal/setup/clusterreach.go`): they resolve the name of the endpoint, dial port 443,
and stop before they change anything when no address answers, with the reason. `clanker
install` runs the same test and only reports it, because the run can be what opens the
path (a new access range). While the public endpoint is still on, the test dials the
interfaces of the private endpoint, so the report says before the update whether this
machine will reach the private API server.

The name of the endpoint (`<id>.<suffix>.<region>.eks.amazonaws.com`):

- In the VPC: EKS associates a private hosted zone of its own with the VPC of the cluster,
  which does not show in the account. It needs `enableDnsHostnames` and `enableDnsSupport`
  on the VPC and `AmazonProvidedDNS` in its DHCP options
  ([EKS user guide, cluster endpoint](https://docs.aws.amazon.com/eks/latest/userguide/cluster-endpoint.html)).
  EKS needs the same two attributes for the nodes to register at all
  ([EKS network requirements](https://docs.aws.amazon.com/eks/latest/userguide/network-reqs.html)).
  The core asks the Amazon DNS server of the VPC (169.254.169.253).
- Outside the VPC: with the public endpoint off, public DNS gives the private addresses
  of the endpoint (same EKS page: "The cluster's API server endpoint is resolved by public
  DNS servers to a private IP address from the VPC"). A machine with a route into the VPC
  needs no DNS forwarding into it. A resolver that drops private addresses for a public
  name (DNS rebinding protection in some home routers and filtering resolvers) hides them;
  the test then says that the name does not resolve.
- In a shared VPC: only the owner of the VPC can change its DNS attributes and DHCP
  options; a participant can read them
  ([VPC sharing, responsibilities](https://docs.aws.amazon.com/vpc/latest/userguide/vpc-share-limitations.html)).
  No AWS page says whether the private hosted zone of EKS works for the cluster of a
  participant. It does not matter for the private endpoint only: public DNS gives the same
  private addresses. A security group of a participant can refer to a group of another
  account in the VPC as `<account>/<group>`; the core, the runners and the cluster are in
  one account.

An apply that turns the public endpoint off on a cluster that exists updates the cluster in
place (`UpdateClusterConfig`, then `DescribeUpdate` until `Successful`;
`tests/endpoint_update.tftest.hcl` plans it with the real provider). AWS says that the
cluster keeps working during an update and that an update "should finish within a few
minutes"
([UpdateClusterConfig](https://docs.aws.amazon.com/eks/latest/APIReference/API_UpdateClusterConfig.html));
the provider waits up to 60 minutes. The new rules attach to the group that the cluster
gives, so OpenTofu makes them after that update, seconds later. `api_from_network` exists
already and does not change, so the runners, the core and a router in the VPC keep their
path; a path through an access range or the router group only gets its rule then.

### The volumes

Every EBS volume that S.R.C. makes is gp3, and the code names the type: a type that comes
from the default of an image, of AWS or of a provider can be gp2 (#398).

- The root disk of each node: the launch template of the node group, `/dev/xvda`, 20 GiB.
- The root and data volumes of a host (`modules/aws/host`), and the storage of RDS.
- The root volume of the core: the image that the installer registers and the launch
  template of the home stack (`internal/setup/stack/aws`).

`internal/setup/volumetype_test.go` fails CI when a layer, a module, the home stack or the
Go code makes a volume, a launch template mapping or an image mapping without gp3, or a
launch template or a node group that leaves the type to a default.

EKS makes the `StorageClass` `gp2` in each new cluster, with the in-tree provisioner
`kubernetes.io/aws-ebs`. Since Kubernetes 1.27 that provisioner sends each request to the
EBS CSI driver, which the cluster does not have, so the class can provision nothing. Every
pack keeps its data on `efs-rwx`. `30-data` deletes `gp2` once for each cluster
(`terraform_data.remove_gp2`, which runs `clanker eks remove-gp2` with the keys of the job),
so that no claim can ask for a gp2 volume when a cluster gets an EBS driver. The step keeps
a class `gp2` that a volume or a claim names, or that has another provisioner, and says
why. No gp3 class replaces it: a block volume needs the EBS CSI driver and its role, and no
pack uses one.

### The tags of the organization

An organization can refuse a create without its tags: a service control policy of one
account refused `ec2:CreateVpc` and `rds:CreateDBInstance` without them (#284). So each
layer with an AWS provider (`10-network` to `50-app`) puts `required_tags` with the
`clanker_*` tags into the `default_tags` of its provider, as `local.default_tags`. A
`clanker_*` tag wins over a required tag with the same key. The provider sends the tags in
each create and tag call. `50-app` makes an AWS resource only for a host pack: its deploy
document.

Some resources do not get the default tags from the provider:

- The node instances and their volumes: the launch template of the node group copies the
  default tags (`data.aws_default_tags`) into its tag specifications.
- The load balancer of `40-platform`: the tags annotation carries the default tags (see
  "The load balancer").
- The EFS access points that the EFS CSI driver makes for a claim get only the tags of the
  driver. No layer passes tags to the driver yet. The removal waits until the driver has
  deleted them (see "The removal").

The values reach a plan in clear: OpenTofu does not carry a sensitive mark from the provider
configuration to `tags_all`, so a plan never marks them. The core gives each value of its
setting `CLANKER_AWS_LAYER_VARIABLES` to its scrubber when it starts, and the scrubber
removes them from what a model or a notification gets. It removes a value shorter than 8
bytes only where the value stands as a whole token, such as `"dev"` in the JSON of a plan,
and not inside a word.

### The removal

`clanker destroy --cloud aws`, which `clanker uninstall --cloud aws` runs, destroys the
layers from `50-app` down. Three kinds of object in the cluster are not in the state of a
layer, and each one can stop a destroy or leave a resource in the account. The removal
handles them in this order (#191):

1. `50-app`: Helm removes the releases of each pack. The pods that an application started
   stay: the servers of the JupyterHub users, the workspaces of Coder, the content jobs of
   Posit Connect.
2. Before `40-platform`: the removal reads the cluster from the outputs of `20-cluster`
   and signs with the session of the operator. It deletes each pod that mounts a claim of
   `40-platform`, with its Job, Deployment or other controller, and waits until no pod
   mounts the claim. Without this step the claim stays `Terminating` (finalizer
   `kubernetes.io/pvc-protection`) and the destroy of `40-platform` waits until the
   provider gives up. A layer applied with this code also has the module `claim` of each
   pack, which runs `clanker claim release` before the claim goes, also when the core
   removes one pack.
3. `40-platform`: the claims, the namespaces (the namespace `<name>-workloads` takes the
   workspaces of Coder with it), Envoy Gateway and the Gateway.
4. After `40-platform`: the removal deletes each Service of type `LoadBalancer` that is
   left, such as the Envoy Service when Helm removed Envoy Gateway before it deleted the
   Service. It waits until each Service is gone: the service controller deletes the NLB,
   its target groups and its network interfaces before it lets the Service go. It then
   waits until the EFS CSI driver has deleted each released volume with the reclaim policy
   `Delete`, which deletes its EFS access point.
5. `30-data`: the storage class, the mount targets, the file system and RDS. `20-cluster`:
   the add-ons, the node group and the cluster. `10-network`.

Each wait stops after five minutes with the names of what is left. A second run after a
failure of step 4 runs the step again while the cluster exists; when the step fails again,
the destroy goes on, and the check at the end of `clanker uninstall` lists what is left: in
the VPC, the load balancers, target groups, security groups and network interfaces with
the tag `kubernetes.io/cluster/clanker-<env>`, and the NLB by its tag `clanker_env`. The EFS
access points carry no tag of the environment, so step 4 waits for them. `DeleteFileSystem`
refuses a file system only while it has mount targets (or a replication), so an access
point does not stop the destroy of `30-data`, and the tagging API finds the file system
while it exists.

## Identities

Only `broker_principal` is in the trust policy of each role. Each role has the permission
boundary and a maximum session of one hour.

| Role | Standing use | Condition to assume it |
|---|---|---|
| `observer` | Yes | None |
| `planner` | Yes | None |
| `debugger` | No | Session tags `clanker_grant` (not empty) and `clanker_env` |
| `runbook` | No | Session tags `clanker_grant` (not empty) and `clanker_env` |
| `applier-<layer>` | No | Session tags `clanker_grant` (not empty), `clanker_env` and `clanker_layer` = `<layer>` |

`planner` has one inline policy with the reads of a plan of layers 10 to 50: the state of
the environment, `Describe`, `List` and `Get` of the configuration of EC2, EKS, RDS, EFS, Elastic
Load Balancing and IAM, `kms:DescribeKey`, the configuration of the buckets of the environment,
and the admin secret of the database of the environment, which the plan of `40-platform`
reads. Of the hosts that a layer makes (`docs/PACKS.md` part E) it reads the documents of
Run Command and the database password parameter of each host, which is in the state of
`40-platform` already. It reads no object of another bucket, no other parameter, no other
secret and no log event.

On Kubernetes the session of `runbook` only signs the tokens of the cluster. `20-cluster`
gives it an access entry with the Kubernetes group `clanker-runbook` and no access policy, and
`40-platform` binds that group to the rights of the runbook identity of the local target in
the application namespace: `get`, `list`, `watch` and `patch` on deployments (`kubectl rollout
status` watches the deployment), `get` and `list` on pods and their logs, and `exec` into the
data pod `<namespace>-data-0` only. Its IAM policy is for the hosts: Run Command with the
fixed documents of a host (`clanker-<env>-kit-*-read`, `-unit`, `-backup`, `-drill`), a
snapshot of a data volume, and the volume of a restore drill, which carries the tag
`clanker_purpose` = `drill` and is the only volume that it can detach or delete.

`debugger` has the same kind of access entry, with the group `clanker-debugger`.
`40-platform` binds that group to the `ClusterRole` `view` in the application namespace, as
the local target does for its debugger. On a host it can send only the document
`clanker-<env>-kit-*-read`.

### Debug sessions and runbooks

For a debug or a runbook grant the broker gives the STS session of the role and a kubeconfig
for the cluster. The kubeconfig comes from the outputs `cluster_name`, `cluster_endpoint` and
`cluster_certificate_authority_data` of `20-cluster`. Its user runs
`clanker eks token --cluster <name> --region <region>`, which signs with the keys of the
session as `aws eks get-token` does. `clanker` is on the PATH of the runner image. The runner
gives the keys only to the environment of kubectl or of the runbook script. The plan and
apply jobs get no kubeconfig: the `kubernetes` and `helm` providers of layers 30 to 50 run
`clanker eks token` with the keys of the job themselves.

The broker passes the session tags in `sts:AssumeRole`. The broker's own IAM policy decides
when it can do so. The session tags are in CloudTrail for each call. The broker also passes
`clanker_work_item` and `clanker_plan`, the first 12 characters of the plan hash, which no
condition reads. The role session name is the work item and the grant ID.

The control plane reads the setting `CLANKER_AWS_BOOTSTRAP`: what `tofu output -json` prints
in `00-bootstrap`. It takes the role ARNs from the output `identities`, and the state backend
and the region of the other layers from the output `state_backend`. At each start it records
these outputs as the outputs of `00-bootstrap`. A setting with an output that the layer does
not have, with a missing output or with a sensitive output stops the start.

The setting `CLANKER_AWS_LAYER_VARIABLES` holds the inputs of layers `10-network` to
`50-app` that belong to the account, as JSON, for example
`{"existing_network_id": "vpc-...", "existing_private_subnet_ids": ["subnet-...", "subnet-..."], "image_registry": "...", "required_tags": {"<key>": "<value>"}, "operator_principal_arn": "arn:aws:iam::...:role/..."}`.
Each job of those layers gets each one as `TF_VAR_<name>`. The scrubber of the control plane
learns each string value at the start, before any plan reaches a model. It removes a value
under 8 bytes only where the value stands as a whole token, not inside a word.

The control plane plans the first deployment when it has `CLANKER_AWS_BOOTSTRAP` (the state
backend and the roles of the broker) and `CLANKER_AWS_RUNNER` (the runner tasks). Without one
of them it serves the dashboard, proposes no deployment and logs the missing setting.

The permission boundary allows only the services that the platform uses. It denies IAM users
and access keys, roles without the boundary, changes to the boundary, to the scope policies and
to the agent roles, changes to the configuration of the state and evidence buckets, and
deletion of evidence. It allows Systems Manager for the hosts that a layer makes, and it
denies `ssm:StartSession` and `ssm:ResumeSession` to every role with the boundary: no agent
role and no instance role opens a shell on a host.

With `dns_zone_id`, the boundary allows Route 53 for one record only: a change of the zone
whose every record name is `*.<app_domain>`, in the normalized form that AWS tests (`\052` for
`*`), and the reads of that zone and of its changes. The boundary is also on the instance
roles of the hosts, whose inline policies `40-platform` writes, so no role with it can change
the names of the dashboard and of the IdP, or another record of the shared zone. The policy of
`applier-40-platform` allows that change for an A record, and the planner reads the zone.
Without `dns_zone_id`, no role with the boundary calls Route 53.

The boundary also denies these reads to every agent role, so that a plan of code from a pull
request cannot get a secret of the control plane:

- `ssm:GetParameter*` on the settings of the control plane. They hold its signing key and its
  database URL. The input `core_parameter_path` of `00-bootstrap` names the path. The default
  `/src` covers each path that the installer uses (`/src/<name>`).
- `ssm:GetParametersByPath` on every path. Parameter Store checks this call against the
  requested path only, so a recursive read of `/` would return the settings anyway.
- `ecs:DescribeTasks` and `ecs:ListTasks`. The job token of a runner is an environment
  override of `ecs:RunTask`, and `DescribeTasks` shows it. The token alone opens nothing:
  the core gives the job only to a first fetch from the private address of the task that it
  started (#182).

### The scope of the agent roles

The account can be shared with other teams. Three managed policies of `Deny` statements keep
each agent role to the resources of its environment: a wrong or hostile plan cannot change,
delete or read the data of a resource of another team or of another environment. Each agent
role has the three policies. They are three because a managed policy holds at most 6,144
characters.

`clanker-<env>-scope` works by name and path:

| Service | An agent role can change, delete or read the data of |
|---|---|
| S3 | The state bucket, the evidence bucket and `clanker-<env>-backup-<account>`. No other bucket, not even to list it |
| IAM | Roles below `/clanker-workload/<env>/`, where `20-cluster` makes the roles of the cluster, and service-linked roles. A role must carry the tag `clanker_env` = `<env>` when it is made, and no agent role can change or remove that tag. `applier-20-cluster` can attach only the five AWS managed policies of the cluster module and `clanker-<env>-scope-workload`. An applier can make and read only the service-linked roles of its layer: EKS, EKS node groups and Auto Scaling for `20-cluster`, RDS and EFS for `30-data`. EKS checks with the rights of the caller that the role of node groups exists |
| EKS | The cluster `clanker-<env>` and its node groups, add-ons, access entries and pod identity associations, by their ARNs and by `cluster/clanker-<env>/*`, which EKS also checks for a call on the existing cluster (#398) |
| RDS | The database and the subnet group `clanker-<env>`, with the default parameter group and option group of the engine |
| CloudWatch Logs | Events and changes only in `/aws/eks/clanker-<env>/` and `/aws/rds/instance/clanker-<env>/` |
| Secrets Manager | Only the admin secret that RDS made for `clanker-<env>`: RDS tags it with `aws:rds:primaryDBInstanceArn`. No agent role writes a secret |
| KMS | No key use and no key change, except through an AWS service, for example RDS with the default key |

`clanker-<env>-scope-tags` works by the tag `clanker_env`. Every layer puts it on what it
makes: the `default_tags` of the provider, the tag specifications of the launch template of the
nodes, and the annotation `aws-load-balancer-additional-resource-tags` of the Envoy `Service`.

- EC2: a change to a resource that exists, and a read of the console, the password or the
  launch data of an instance, need the tag on that resource. This covers security group
  rules, route tables, routes, network interfaces and the attachment of one resource to
  another, because each of these calls names the group, the table or the interface.
- EC2 and EFS: a create must carry the tag in its request. The test names the new resource
  only, not the VPC or the subnets of the existing network that the create also names.
- EC2: no agent role can make a VPC peering connection, a VPC endpoint, a VPN, a transit
  gateway attachment, a traffic mirror session, flow logs, a spot request or a fleet. No layer
  makes them, and they open a path into or out of the network.
- Elastic Load Balancing, Auto Scaling, ECR, EFS and CloudWatch: a change needs the tag on the
  resource. No layer makes a load balancer, a group, a repository or an alarm, so the agent
  roles cannot make one.
- Once a resource has `clanker_env`, no agent role can change or remove that tag.

These calls are not scoped, and why that is acceptable:

- The roles that `20-cluster` makes for EKS, the nodes and the EFS CSI driver have the boundary,
  not the scope of the agent roles. AWS and the controllers in the cluster use them, and the
  network interfaces, security group rules, load balancers and access points that they make
  carry no tag of the environment. Their rights are the five AWS managed policies of the
  cluster module. What keeps them to the environment (#212, #356):
  - `clanker-<env>-scope-workload`, which `20-cluster` attaches to each of the three roles,
    refuses each EKS and EKS Auth call outside `cluster/clanker-<env>` and
    `cluster/clanker-<env>/*`. `AmazonEKSWorkerNodePolicy` allows `eks:DescribeCluster` and
    `eks-auth:AssumeRoleForPodIdentity` on every cluster of the account; the agent of EKS Pod
    Identity makes the second call with the node role. `workload-permissions.yaml` lists the
    calls of these roles, and `scripts/verify/aws-permissions-check.sh` checks that no `Deny`
    refuses one of them. No live run has shown these calls yet, so each entry has
    `form: guessed`.
  - The launch template of the nodes has a hop limit of 1 for the instance metadata, so a pod
    without the host network cannot take the credentials of the node role. The VPC CNI,
    kube-proxy and the agent of EKS Pod Identity run on the host network. The controller of
    the EFS CSI driver gets its own role through Pod Identity and reads the zone of its node
    from the Kubernetes API when it has no metadata.
  - The role of the EFS CSI driver trusts EKS Pod Identity only for the service account
    `efs-csi-controller-sa` in `kube-system` of the cluster `clanker-<env>` (the session tags
    `eks-cluster-name`, `kubernetes-namespace`, `kubernetes-service-account`).
  - Not scoped yet: `AmazonEKS_CNI_Policy` and `AmazonEKSClusterPolicy` act on the network
    interfaces, security groups and load balancers of the whole account,
    `AmazonEC2ContainerRegistryPullOnly` pulls from every repository, and
    `AmazonEFSCSIDriverPolicy` can delete an access point of the driver of another cluster.
    AWS allows a scope by tags, but the calls of the VPC CNI and of the service controller
    must be seen in a live run first: a `Deny` that misses one stops pod networking (#356).
    `permaudit workload-calls` reads those calls from CloudTrail (`docs/HANDOFF.md`, "The calls
    of the roles of the cluster"), and a Go test refuses a `Deny` of
    `clanker-<env>-scope-workload` whose actions `workload-permissions.yaml` does not list.
- The security group of the cluster: EKS makes it with the tag `aws:eks:cluster-name` and not
  with `clanker_env`. `20-cluster` adds the rules of the API server to it. A change to a
  group with `aws:eks:cluster-name` = `clanker-<env>` is allowed. No caller can set a tag
  that starts with `aws:`.
- A create in the existing network names the VPC and the subnets of the account, which it does
  not change. Only the new resource must carry the tag.
- The path ARN `arn:aws:eks:<region>:<account>:/createaddon`, which names no cluster. EKS has
  checked the create of an add-on and its tags against it (#300). The create also names the
  cluster, and the scope still checks that ARN. No other path ARN without a cluster passes.
- `cluster/clanker-<env>/*`. For `UpdateClusterConfig` on an existing cluster, EKS checks
  `cluster/clanker-<env>` and a second resource that matches this pattern (probed, #398).
  A cluster name cannot contain `/`, so the pattern names no other cluster.
  `docs/HANDOFF.md`, "The path ARNs of EKS", tells how it was found.
- A call that an AWS service makes for the role (`aws:ViaAWSService`): EFS makes the network
  interfaces of its mount targets, and RDS makes its admin secret and uses the default keys.
  The service acts only on the resource that the scoped call named.
- Reads of configuration: `Describe` and `List` calls of EC2, EKS, RDS, EFS, Elastic Load
  Balancing and IAM have no resource-level permissions, so the planner and the observer read
  the configuration of the whole account. `ec2:DescribeLaunchTemplateVersions` shows the user
  data of each launch template of the account. The observer keeps the AWS managed policies
  `ViewOnlyAccess` and `CloudWatchReadOnlyAccess`, inside the scope.
- `sts:GetCallerIdentity` needs no permission.

`clanker-<env>-scope-hosts` works on the hosts that a layer makes (`docs/PACKS.md` E.11):

- Documents of Run Command: an agent role can make, change, delete or send only
  `document/clanker-<env>-*`. `applier-40-platform` writes the fixed documents
  `clanker-<env>-kit-*`, and `applier-50-app` writes only the deploy documents
  `clanker-<env>-deploy-*`, so a step of an upgrade cannot change what the debugger and the
  runbooks run.
- `ssm:SendCommand` reaches only an instance with `clanker_env` = `<env>`.
- No association, automation or change request of Systems Manager.
- Parameters: no read and no write outside `parameter/clanker-host/<env>/*`, except the read
  of the public parameters of Canonical with the images of Ubuntu.
- `ec2:CreateSnapshot` names the volume, with its tags, and the new snapshot, with the tags of
  the request only. The volume must have the tag of the environment, and the request must
  carry it. A volume from a snapshot needs a snapshot with the tag of the environment.
- No copy and no sharing of a snapshot or an image.

### The calls that the layers need

`permissions.yaml` lists each AWS call that the planner and the appliers make for the layers
10 to 50, with the resource ARN and the context keys that decide it: the calls of the
provider, the calls that a service makes with the rights of the role (service-linked roles,
`iam:PassRole`, the default KMS keys, the admin secret of RDS, the tag action of a tagged
create, `ec2:RunInstances` for the launch template of the nodes) and the reads of a plan.
CI checks that the policies of this README allow each entry
(`scripts/verify/aws-permissions-check.sh`), with two made-up required tags on each create
and tag call, so that a policy that refuses a tag key other than `clanker_*` fails the
check. A change to a layer that makes a new call adds
it to the table: a new AWS resource or data source type without an entry fails a Go test of
`internal/permtable`. A change to a policy that drops a needed call fails the check.
`docs/HANDOFF.md`, "The AWS permission audit", tells how to check the roles of a live
environment with `iam:SimulatePrincipalPolicy`. The core does the same for the applier of
each plan before its approval, with the table at the commit of the plan ("The rehearsal of a
plan").

## Bootstrap sequence

1. The `terraform.tfvars` files do not set `env_name`, `state_location`, `region` or
   `broker_principal`, because a value in the file replaces a `TF_VAR_*` value. The job
   gives them: `state_location` is a bucket name that is free for `00-bootstrap` and the
   same bucket for the other five layers, and `broker_principal` is the ARN of the broker's
   IAM role. With an S3 backend in the job, the runner sets `state_location` to the bucket
   of the backend. A plan without these values fails with a missing variable.
2. `00-bootstrap` creates the state bucket, so its first apply cannot use that bucket.
   `clanker bootstrap` applies the layer with local state and then moves the state to S3.
3. Give `image_registry` to `10-network`, and the existing VPC and subnets if the
   environment uses them. Give `operator_principal_arn`, `cluster_api_cidrs` and
   `cluster_api_security_group_ids` to `20-cluster`, and `required_tags` to each layer. The
   control plane gives them from `CLANKER_AWS_LAYER_VARIABLES`.
4. Apply the layers in sequence from `10-network` to `50-app`. Each layer reads the layers
   below it from the state bucket.
5. Push the Paperboat images to `<image_registry>/paperboat` before `50-app`.

No layer needs the AWS CLI. The `kubernetes` and `helm` providers of layers 30 to 50 get
the token of the cluster from `clanker eks token`. The input `eks_token_command` names the
program, `clanker` on the PATH by default. The runner gives each job its own path, and so
does the installer when it destroys the layers. To run `tofu` for these layers by hand, put
`clanker` on the PATH or give `-var eks_token_command=<path of clanker>`.

## Cost estimate

This is an estimate. It uses on-demand list prices for `us-east-1` and the values in the
`terraform.tfvars` files. It does not include tax or data transfer to the internet. Check the
AWS pricing pages before you rely on it.

| Item | Size | USD each hour | USD each month (730 hours) |
|---|---|---|---|
| EKS control plane, standard support | 1 cluster | 0.100 | 73 |
| Worker nodes | 2 × `t4g.medium` | 0.067 | 49 |
| Node disks | 2 × 20 GiB gp3 | 0.004 | 3 |
| NAT gateway | 1, plus about 20 GB processed | 0.046 | 34 |
| Network Load Balancer | 1, internal, low traffic | 0.024 | 18 |
| Public IPv4 addresses | 1 (NAT gateway) | 0.005 | 4 |
| RDS for PostgreSQL | `db.t4g.micro`, one zone | 0.016 | 12 |
| RDS storage | 20 GiB gp3 | 0.003 | 2 |
| EFS | about 1 GiB, elastic throughput | 0.001 | 1 |
| S3, Secrets Manager | 3 small buckets, 1 secret | 0.002 | 2 |
| **Total** | | **about 0.27** | **about 200** |

With `existing_network_id`, `10-network` makes no NAT gateway and no public IPv4 address, so
the total is about 0.22 USD each hour (about 160 each month). The images are in the registry
of the installer, which is not in these layers.

The fixed charges are about 80 % of the total. The cluster, the NAT gateway and the load
balancer cost the same with no traffic.

## What is validated and what is not

Validated, with no errors and no warnings:

- `tofu fmt -check -recursive platform`
- `tofu init -backend=false` and `tofu validate` in each of the six root modules
- `tofu test` with mock providers in each root module that has a `tests` directory. The tests
  check the configuration that OpenTofu plans, not the behaviour of AWS

Not done:

- No `tofu plan` and no `tofu apply`. No AWS account was used. IAM policy content, EKS add-on
  defaults, version availability and service quotas are not tested.
- The conformance suite did not run against AWS.
- `40-platform` and `50-app` were validated against stub copies of `modules/shared/platform`
  and `modules/shared/app` that contain only variables and outputs.

## Known limits

- Inside the scope, the applier roles have service-level permissions on the resources of
  their environment. Make them narrower after the first real plan shows the exact actions.
- `scripts/verify/aws-emulator-scope.sh` checked the scope in AWS Emulator, which counts
  each condition of a policy for EC2, EKS, RDS and CloudWatch Logs as true. The tag test of
  `clanker-<env>-scope-tags` is checked by `tofu test` of `00-bootstrap` only, not by an
  evaluation of IAM.
- `applier-30-data`, `applier-40-platform` and `applier-50-app` are cluster administrators in
  Kubernetes.
- With `existing_network_id`, `10-network` checks that each subnet is in the VPC. It does not
  check that the subnets are private or that each is in a different zone. EFS, RDS and the
  load balancer need one subnet in each zone.
- AWS gives the service controller of the cloud provider only critical bug fixes, and
  recommends the AWS Load Balancer Controller for new load balancers.
- The RDS admin secret rotates. The application connects as its own role, so a rotation
  does not change its `DATABASE_URL`. Each apply of `40-platform` reads the admin password
  again and writes it into the secret of the Job before the Job runs.
- The Kubernetes API endpoint is private only. A machine outside the network that removes
  the environment needs a route into it (see "The API server").
- The wait for the load balancer address runs in the first apply of `40-platform` only. If the
  `Service` loses its address later, the next plan fails on the empty `public_address`.
- No pod has an IAM role for the backup bucket yet. The component that writes backups needs
  an EKS Pod Identity association.
- CloudTrail is the audit source in the plan. These modules do not create a trail.
