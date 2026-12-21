# Application packs — design

This document has five parts. Part A says how an application pack works today and what
the core requires from it. Part B is a proposal: a standard way to gather health and
observability data, so that a pack can describe a legacy application that does not run on
Kubernetes, also on servers in a data centre. Section B.13 has what is decided and what is
open. Part C is the design of several packs in one environment. Part D is built: the values
that a person gives when a pack is installed, such as the licence of Posit Connect. Part E
is decided, and its steps 1 to 4 are built: the runtime on hosts that AWS makes, with Posit
Connect on a virtual machine as its first pack.

`docs/PLAN.md` section 5.7 has the rules of a pack. `apps/paperboat/PACK.md` has the fields
of the manifest and the commands.

## Part A — How a pack works before schema 2

Part A describes the code at the commit `d182274`, before the first step of section B.14.
The places in the code are those of that commit. `apps/paperboat/PACK.md` has the manifest
of today.

### A.1 The path of a pack

1. **Import.** `clanker pack import URL --tag TAG` clones one tag, checks the pack and
   copies it to `<data>/packs/<name>/<version>/`. A lock file keeps the address, the tag,
   the commit and the SHA-256 of the files (`internal/packstore/packstore.go`).
2. **Load.** `clanker up` and `clanker setup` read one pack: the one in `apps/`, or the one
   that `--pack` names. `pack.Load` refuses an unknown field, checks each value against a
   fixed pattern and checks that the files exist (`internal/pack/pack.go:124`).
3. **Seed.** At the first start of an environment, the control plane copies the chart to
   `<mount>/<chart>` in the platform repository, the note of the first release and the
   chart to the releases repository, and the runbooks to `jobs/` in the runbooks
   repository (`cmd/clanker/up.go:175`). A pack cannot change after that
   (`apps/paperboat/PACK.md`, "Not in the pack").
4. **Use.** One `pack.Pack` value goes to each component of the core. The table shows what
   each one reads.

| Component | Reads from the pack | For |
|---|---|---|
| Detector (`internal/detect`) | `layer`, `version_variable`, `releases.*`, `title`, `health.probe_name` | The release finding and the incident finding |
| Monitor (`internal/monitor`) | `layer`, `url_output`, `version_variable`, `health.*` | Health samples, the check after an apply, snapshots |
| Orchestrator (`internal/orchestrator`) | `chart`, `mount`, `layer`, `namespace`, `debug_commands` | The layers that a change touches, the debug session |
| Agent (`internal/agent`) | `deployments`, `incident_deployment`, `releases.*`, `namespace`, `health.probe_name` | Prompts, the mitigation, the write-up |
| API (`internal/api`) | `name`, `title`, `layer`, `version_variable`, `url_output`, `releases.*`, `topology.*` | Version lists, the topology view |
| Local start (`cmd/clanker/up.go`, `internal/localtarget`) | `namespace`, `data_namespace`, `build` | The rights of the identities, the images |
| Simulator (`internal/sim`) | Names of the pack, and facts of Paperboat that no field has | The scenes of the demonstration |
| Eval suite (`evals/`) | `evals/` | The samples of `investigator_diagnosis` |

### A.2 The required interface

`apps/paperboat/PACK.md` lists the fields. The core also depends on things that no field
says. A pack that does not meet them loads, but it does not work.

**The layer of the application**

- `layer` must be `50-app`. The pattern permits each name of the form `NN-name`, but the
  layers are a fixed list (`internal/orchestrator/types.go:56`), the drift check plans a
  literal `50-app` (`internal/detect/detect.go:255`), and the identities of the local
  target name it (`internal/localtarget/identities-app.yaml`).
- `mount` must be `apps/paperboat`: the stack has the path of the chart as a literal
  (`platform/stacks/local/50-app/main.tf:34`).
- The layer has an output with the name of `url_output`, one base URL
  (`internal/monitor/monitor.go:38`), and an output with the name of `version_variable`,
  the version that runs (`internal/monitor/monitor.go:172`).
- When the URL output is absent, nothing fails. The check after an apply passes
  (`internal/monitor/monitor.go:173`) and the monitor skips the environment
  (`internal/monitor/monitor.go:129`).
- An upgrade is a change of one line `name = value` in the file `terraform.tfvars` of the
  layer (`internal/agent/author.go:91`). Versions are three numbers; a suffix does not
  change the order (`internal/detect/detect.go:129`).
- The pack must have a chart, a build program and the note of the first release
  (`internal/pack/pack.go:146`). There is no other form of deployment code.

**Health**

- Health is three HTTP `GET` requests on that one URL. No other protocol exists. Only the
  status 200 passes, and a request has 4 seconds (`internal/monitor/monitor.go:34`, `:97`).
- `health.version_path` answers JSON with a string field `version`
  (`internal/monitor/monitor.go:86`).
- A sample is `ok`, `total`, `p95_ms` and `version` for one probe path, with the time and
  the environment (`internal/monitor/monitor.go:110`).
- The limits are in the code of the core, not in the pack:

| Rule | Value | Place |
|---|---|---|
| On a first deployment, the check after the apply first waits for any answer of the address, as a new load balancer answers only after its first health checks | 10 minutes | `internal/monitor/monitor.go:45` |
| The check after an apply waits for ready and the wanted version | 90 s | `internal/monitor/monitor.go:326` |
| The canary fails | 10 % errors or more, of 40 requests | `internal/monitor/monitor.go:365` |
| An incident opens | More than 20 % errors in each of the last 3 samples, when no change applies and no incident is open | `internal/detect/detect.go:303` |
| An incident is recovered | 20 of 20 requests succeed, inside 90 s | `internal/agent/incident.go:104` |
| The topology view shows a node as unhealthy | Under 90 % success, and only on the node with the name `api` | `internal/api/views.go:408`, `:416` |

**The debug session**

- Each debug command is a `kubectl` argument list. The verbs are `get`, `logs`, `describe`
  and `top` (`internal/pack/debug.go:11`). The core adds `-n <namespace>`
  (`internal/pack/pack.go:200`).
- The job type carries a kubeconfig and `kubectl` argument lists
  (`internal/jobspec/jobspec.go:71`, `:81`), and the runner starts `kubectl`
  (`internal/runner/client.go:203`, `internal/runner/runner.go:559`).
- On the local target the credential is a token for the identity `debugger`, which has the
  role `view` in the namespace of the pack only (`internal/localtarget/identities-app.yaml`).
- The transcript has a line `$ kubectl …` before the output of each command
  (`internal/orchestrator/runbook.go:369`). The output is scrubbed and cut to its last
  2800 characters (`:315`). The model gets 14000 characters at most
  (`internal/agent/incident.go:37`).

**Mitigation and runbooks**

- The Investigator gives a mitigation runbook one parameter, `deployment`
  (`internal/agent/incident.go:84`). `pack.Load` checks the values of that input only when
  the input is there (`internal/pack/parts.go:157`). A mitigation runbook without it
  loads, and then each incident goes to a person.
- A runbook script gets `KUBECONFIG` as its credential (`internal/runner/runner.go:485`).
  It also gets `STATE_DIR`. On the local target that directory holds the kubeconfig of
  the administrator (`cmd/clanker/up.go:300`), so a script of a pack can read it there.
- The rights of the identity `runbook` are in the core: on the local target it can patch
  deployments and read pods in `namespace`, and start a command in a pod of
  `data_namespace`. It has no right on a stateful set. When the namespace does not exist,
  the rights are not bound and nothing reports it
  (`internal/localtarget/credentials.go:69`).
- The prompt of the Investigator names the runbook `restart-deployment` and speaks of pods
  that are "Running and Ready" (`internal/agent/prompts/investigator.txt:7`, `:12`). The
  answer without a model names `restart-deployment` (`internal/agent/incident.go:41`), and
  the write-up says "Restart" (`internal/agent/incident.go:183`, `:216`).
- The eval cases expect `restart:<deployment>` and hold `kubectl` transcripts
  (`apps/paperboat/evals/investigator_diagnosis.json`). The checks of the suite name
  `restart-deployment` too (`evals/src/clanker_evals/checks.py:20`), so they are not the
  same for every pack.

**Topology, storage and the simulator**

- The nodes of the platform are a fixed list with `cluster` and `nodes` in it
  (`internal/pack/pack.go:114`).
- The storage check reads samples of one volume with a fixed name, `postgres-data`, and
  proposes a larger value of one variable of the layer `30-data`
  (`internal/monitor/volume.go:8`, `internal/detect/storage.go:175`). Only the simulator
  writes these samples (`internal/sim/storage.go:63`). No collector reads the fill level
  of a real volume.
- The simulator needs the runbooks `db-backup`, `db-maintenance` and `restore-drill` and a
  fault endpoint of Paperboat (`internal/sim/simulator.go:204`, `:302`).

### A.3 What stops an application that is not on Kubernetes

| Need | Today |
|---|---|
| Say what the parts of the application are | `deployments`, `namespace`, `data_namespace` |
| Read the state of a part | `kubectl get` in a namespace |
| Read logs and events | `kubectl logs`, `kubectl get events` |
| Check health with no HTTP endpoint | Not possible |
| Check health when the core has no network path to the application | Not possible: each request counts as an error |
| Find the version with no version endpoint | Not possible |
| Limit a credential to the application | A Kubernetes role in a namespace |
| Give a runbook its credential | `KUBECONFIG` |
| Ship the deployment code | A chart |
| Start a runner near the application | Only a process on the machine of the core (`internal/launch/local.go:31`) |

## Part B — Proposal: one standard for health and observability

### B.1 Goals

1. One pack format describes an application on Kubernetes, on virtual machines, and on
   servers that exist already in a data centre.
2. The detectors, the Investigator and the eval suite read one format of data. They do not
   read the output of a tool of one runtime.
3. The rules of `docs/PLAN.md` section 5.7 stay true. A pack is untrusted input. A pack
   cannot give a model a tool, and no text of a pack becomes a command. A pack does not
   install the guard that limits it.

Not a goal: a general monitoring system. The core keeps only what its detectors and the
Investigator use, and a fixed list of series for the charts of section B.16.

### B.2 Terms

| Term | Meaning |
|---|---|
| Component | One part of the application that runs: a deployment, a service of the operating system. It replaces "deployment" in the manifest, the runbooks, the prompts and the eval cases |
| Instance | One copy of a component: a pod, or the unit on one host |
| Runtime | The kind of system that runs a component. The core has a closed list of runtimes |
| Collector | The OpenTelemetry Collector: a program that stays on a host, in a cluster or in a site, gathers data and sends it to the core |
| Check | A test of the application: a request, a connection, the result of a job |
| Observation | The record that the core makes from the data of the collectors and of the checks. It has one format for every runtime |
| Site | A network that the core cannot reach from outside: a data centre, a private network |
| Site runner | A runner that stays inside a site and gets its jobs from the core |

### B.3 The pack declares, the collector collects

**Decided 2026-11-20 by the owner:** the OpenTelemetry Collector gathers the standing
health and observability data. The project does not write its own collectors for that
data. The read of logs in a debug session stays apart, under a grant (section B.7); that
part is the recommendation of this document, and section B.13 has it as an open row.

A pack does not bring a configuration of the collector, and it does not bring a program.

| | A. Declared (this design) | B. Scripts or configuration in the pack |
|---|---|---|
| The pack brings | Names and numbers: the components, their runtime, the checks | Programs that read the application, or a configuration of the collector |
| What runs | The collector of the project, with a configuration that the core writes | The code or the configuration of the pack |
| A new kind of application needs | A new runtime in the core, when no runtime fits | Only a new pack |
| What a pack can make a host do | Nothing outside the fixed reads | Any read that the collector can do, and any use of the network |

The core writes the whole configuration of a collector from a template. A value of a pack
fills only a place for one checked value: a unit name, a port, a path below a permitted
directory, a pattern. Section B.7 has the rules.

**What the collector gives, and what the project still writes.** The versions are those of
2026-11-20: the collector core 0.165.0 and the contrib components 0.165.1. The stability
is what each component states.

| Data | Component of the collector | Stability |
|---|---|---|
| State and instances on Kubernetes | Receiver `k8s_cluster` | Beta |
| Volume fill and pod memory on Kubernetes | Receiver `kubeletstats` | Beta |
| Image tag, start time of a pod | Receiver `k8s_cluster`, processor `k8sattributes` | Beta, stable |
| Active state and restarts of a unit | Receiver `systemd` | Alpha |
| Fill of a file system, memory | Receiver `hostmetrics` | Beta |
| HTTP and TCP checks | Receivers `httpcheck`, `tcpcheck` | Alpha |
| Lines of a log file, lines of the journal | Receivers `filelog`, `journald` | Beta, alpha |
| A count of log lines that match a pattern | Connector `count` | Alpha |
| Sending to the core, with a queue on the disk | Exporter `otlphttp`, extension `file_storage` | Stable, beta |

The project writes:

1. **The generator of the configuration**, from the manifest and the approved targets.
2. **The endpoint of the core** that receives the data and reduces it to the observation
   (section B.6).
3. **One receiver of its own**, built into the collector, for what no component gives on a
   host: the sub state and the result of a unit, the start time of its main process, the
   last run of a timer and its result, and the first line of a version file. The rule for
   a service that fails in a loop and the check kind `job` need it.
4. **The reads of a debug session**, on a host and on Kubernetes (section B.7).
5. **A build of the collector** with only these components, made with the builder of the
   collector project, at a pinned version. The full contrib archive has 115 MB; the
   smallest official build has 13 MB. The size of this build was not measured.

Five of the components are alpha. Their names of metrics and their settings can change
between versions, so the version is pinned and a new version is a reviewed change.

### B.4 Components and runtimes

The manifest gets a list `components`. It replaces `deployments`, `namespace` and
`incident_deployment`.

| Field | Meaning |
|---|---|
| `name` | The name of the component in findings, prompts, runbook inputs and the topology |
| `runtime` | `kubernetes` or `systemd`. Section B.13 has a third, `docker` |
| `workload` | For `kubernetes`: the name of the deployment or the stateful set |
| `unit` | For `systemd`: the name of the unit, for example `ledger-app.service` |
| `required` | `true` when the application does not work without this component |
| `shared` | Optional. `true` when the unit serves other applications too, for example a web server with several sites. No mitigation runbook can name a shared component |
| `log_path` | Optional, for `systemd`: a log file of the component, when it does not write to the journal. The logs then come from this file, which also keeps the logs of a shared unit apart |

**Where a component runs.** The pack does not say. A layer of the platform does, with one
new output, `targets`: for each component, the namespace on Kubernetes, or the list of
host addresses for `systemd`.

- The output is in a layer below the layer of the application: the layer `40-platform`,
  which has the namespace today, or the layer of the site. The pack brings neither. The
  identity that applies the layer of the application then has its rights before the
  first apply of that layer.
- The value comes from the state that an approved apply wrote, the same as `url_output`.
- For hosts that no layer creates, the layer of the site takes the addresses as
  variables and returns them as outputs. A person approves that apply, so a person
  approves the inventory.
- The approval page shows the targets. The core refuses a namespace that belongs to the
  cluster or to the control plane, and an address that is loopback, link-local or
  outside the ranges that the environment permits.
- The broker binds the rights of the identities to the targets after that apply. Today it
  binds them from the manifest (`internal/localtarget/credentials.go:59`).
- On a host, the units and the log files of the manifest are a part of the scope, and
  the pack writes them. Section B.7 says who approves them.

**What is gathered.**

| Data | `kubernetes` | `systemd` |
|---|---|---|
| State | Wanted and ready instances of the workload, the phase of each pod | The active state of the unit on each host; the sub state and the result from the receiver of the project |
| Restarts | The restart count of each container | The count of automatic restarts of the unit |
| Start time | The start time of the pod | The start time of the main process, from the receiver of the project |
| Version | The image tag of each instance | The first line of the version file, from the receiver of the project |
| Volumes | Capacity and free space of each volume claim | The use of the file system of each path |
| Memory | The memory of each pod | The memory of the unit |
| Logs and events | Not gathered by the collector | Not gathered by the collector |

- The collector sends no log line and no event to the core. Section B.7 says why and how
  the Investigator reads them.
- The receiver of the project reads named properties of a unit only. The full properties
  of a unit can hold its environment variables, and those can hold a secret.
- The active state alone is not enough. A service that fails and starts again in a loop
  reports "activating", so the sub state is needed.
- On Kubernetes, the fill of a volume comes from the statistics of a node. No role in a
  namespace can read them: the collector needs the right `get` on `nodes/stats` for the
  cluster. This collector therefore belongs to the layer of the platform, not to a pack.
  The path through the proxy of the API server needs the right `nodes/proxy`, which
  Kubernetes documents as more than a read. The design does not use it.

**The states.** The core maps what the collector sends to four states.

| State | `kubernetes` | `systemd` service | `systemd` timer |
|---|---|---|---|
| `ok` | Each wanted instance is ready and has the new specification | Active and running on each host, with no new restart | The timer is active: it waits for its next run |
| `degraded` | One instance or more is ready, but not all; or a container started again since the last observation | Active on some hosts; or it starts, stops or reloads; or it started again since the last observation | Active on some hosts |
| `down` | Instances are wanted and none is ready | Failed, inactive, or in a loop of restarts, on each host | The timer is not active |
| `unknown` | No data arrived in time, or the cluster did not yet read the last change | No data arrived in time from a host, or the unit is not there | No data arrived in time |

- `unknown` is a real value. The detectors do not read `unknown` as `ok`.
- The four states are those of a long convention of monitoring programs: OK, warning,
  critical, unknown.
- A timer and the service that it starts are two units, and both are read. The state of
  a timer says only that it will run. The result of its last run is the check of the kind
  `job` (section B.5), so a timer that had no run since an apply is `ok`.
- A service that runs one time and ends is healthy when it is inactive and its result is
  a success.

**Volumes.** The manifest gets a list `volumes`: a `name`, a `component`, and `claim` (the
volume claim, for `kubernetes`) or `path` (a file system path, for `systemd`). An optional
`size_variable` names the variable of the layer that sets the size. On a host, the
collector reports a file system by the point where it is mounted, so the host kit
(section B.7) finds that point for each path when it writes the configuration.

**Diagnostics.** The debug session of a pack becomes a list of reads. It replaces
`debug_commands`:

```json
"diagnostics": [
  {"read": "logs", "component": "api", "lines": 30},
  {"read": "events"}
]
```

A read is `logs` or `events`, optionally with one component of the pack, and `lines` from
1 to 200. There is nothing else to check: no flag, no word, no format. The state, the
volumes and the checks are not reads: the Investigator gets the newest observation.

### B.5 Checks

`health` becomes a list `checks`. Each check has a `name` with the pattern of a component
name, a `kind`, and the fields of its kind.

| Kind | Fields | Passes when |
|---|---|---|
| `http` | `path`, optional `status` (default 200), optional `from`; with `from` `host` also `component` and `port` | The answer has the status |
| `tcp` | `address_output`; or, with `from` `host`, `component` and `port` | The connection opens |
| `log-match` | `component`, `pattern`, `limit` (0 to 100) | The log lines of the component in the last 5 minutes have `limit` lines or fewer that match the pattern |
| `job` | `component` (a timer), `max_age_hours` (1 to 168) | The last run passed and is not older than the limit |

**Where a check runs.** `from` has two values.

| `from` | The check runs | Against |
|---|---|---|
| `outside` (default) | In the core, with the code of today, when the core has a network path. For an environment in a site: in the collector of the site, which runs beside the site runner | The URL of `url_output`, or each address of `address_output`: an output of the layer with a list of `host:port` values, under the address rules of section B.4 |
| `host` | In the collector on each host of `component` | `localhost` and `port`. For a database that listens only on its host, or a port behind a load balancer |

- The check of the core sends many requests in one sample, as today. A check of the
  collector gives one result for each interval. Section B.8 has the rules for both.
- A check with no result in time has the state `unknown`. It is not a failed check. Today
  a request with no network path counts as an error (`internal/monitor/monitor.go:93`).

**The primary check.** One check has `"primary": true`. The incident rule and the recovery
rule read it. It is of the kind `http`, `tcp` or `job`. An application with no listener,
for example a set of jobs that run at night, has a `job` check as its primary check.

**The other checks.** Each check must pass in the canary after an apply. A check that is
not primary opens no incident when it fails. Its result is in the observation, for the
Investigator and for the dashboard.

**Limits.** `status`, `limit` and `max_age_hours` say what one check is, as the probe path
does today. They do not change the rules of section B.8, which the core fixes.
`clanker pack validate` prints them and the event `pack.loaded` records them.

**`log-match`.**

- The pattern goes into the configuration of the collector on the host. The collector
  counts the lines that match and sends only the count. No log line leaves the host for
  this check.
- The pattern is a value in a configuration file. It is never a part of a command line.
- The pattern is a regular expression of the Go syntax, 200 characters at most. The Go
  package guarantees a run time that is linear in the size of the input.
- The collector reads `${…}` in a value as a reference to a file or to a variable of the
  environment. The generator writes each `$` of a pattern in the escaped form, and the
  build of the collector has no source of configuration over the network.
- The count of the collector grows without end. The core takes the difference between
  two observations.

**The version that runs** comes from `app_version`, with one of these sources. The field
`version` of the manifest is the version of the pack.

| Source | Fields | The version is |
|---|---|---|
| `http-json` | `path` | The field `version` of the JSON answer. This is the source of today. It gives one value for the application, in the field `version.running` of the observation. Only the core can read it, so it is not for an environment in a site |
| `file` | `component`, `path` | The first line of a file on each host of the component. The path is relative to a directory that the host permits (section B.7). A symbolic link that leaves that directory is refused |
| `image` | `component` | The tag of the image of each instance. For `kubernetes`, and for `docker` |
| `layer` | none | The output of the layer. The control plane then knows only what it deployed, not what runs |

- The core removes one `v` at the start of a value and the build part from the first `+`,
  and keeps a `-suffix`: `v2.38.11+abc1234` is `2.38.11`.
- A value that does not match the pattern of a version is `unknown`.
- Instances of one component that report different versions are a failed check.
- With the source `layer`, no running version is checked. The approval page of the first
  deployment and the text of each canary say so, and `clanker pack validate` prints it.
  Section B.13 has the alternative: refuse the source.

### B.6 The observation

The core reduces the data of the collector and of its own checks to one record. This is
the standard that the detectors, the Investigator and the eval cases read.

```json
{
  "schema": 1,
  "env": "prod",
  "at": "2026-11-20T10:15:00Z",
  "application": "ledger",
  "version": {"wanted": "4.2.1", "source": "file"},
  "components": [
    {"name": "app", "runtime": "systemd", "state": "ok", "wanted": 2, "ready": 2,
     "instances": [
       {"id": "host-1", "state": "ok", "version": "4.2.1", "restarts": 0,
        "started": "2026-11-11T02:10:00Z"},
       {"id": "host-2", "state": "ok", "version": "4.2.1", "restarts": 0,
        "started": "2026-11-11T02:14:00Z"}
     ]}
  ],
  "checks": [
    {"name": "login", "kind": "http", "primary": true, "ran_from": "site",
     "state": "ok", "ok": 20, "total": 20, "p95_ms": 41}
  ],
  "volumes": [
    {"name": "app-data", "instance": "host-1", "used": 41200000000, "total": 107000000000}
  ],
  "logs": [{"component": "app", "instance": "host-1", "text": "…"}],
  "events": [{"at": "2026-11-20T10:02:11Z", "component": "app", "text": "…"}]
}
```

- `state` is one of `ok`, `degraded`, `down` and `unknown`, for a component, an instance
  and a check.
- `wanted` is the number of instances that the specification of a component asks for, and
  `ready` is the number that are ready.
- `ran_from` is `core`, `site` or `host`.
- With the version source `http-json`, `version` also has the field `running`, and the
  instances have no version.
- `logs` and `events` are only in the observation of a debug session. Their `text` holds
  text of the application. The core scrubs it and frames it as untrusted data, as it
  does with the transcript today.
- No other field holds free text. A version must match the pattern of a version.
- `restarts` is the number of restarts since the last observation. The collector sends a
  count that grows and that can go back to zero; the core takes the difference.
- `started` is the time at which the main process of the instance started last.
- `ok`, `total` and `p95_ms` of a check of the collector come from its results in one
  sample period (section B.8).
- An entry for memory has the form of a volume entry, in its own list. `total` is absent
  when the component has no limit.

The core keeps the record and the series of section B.16, and nothing else. It is not a
general store for metrics: what a collector sends and neither of them uses is dropped.

Who reads it:

| Reader | Today | With the observation |
|---|---|---|
| Health history | `ok`, `total`, `p95_ms`, `version` of one probe | One row for each check and each component state, by name |
| Incident detector | Error rate of the probe | Section B.8 |
| Storage detector | Samples that only the simulator writes | `volumes`. It proposes a larger size only for a volume with a `size_variable`. For a disk of a server it opens the finding for a person and proposes no change |
| Investigator | The text of `kubectl` commands | The newest observation, and the logs and the events of the debug session as scrubbed text |
| Topology view | A health value on the node `api` | The state of each component |
| Eval cases | `kubectl` transcripts | Observations. `expect` becomes `<runbook>:<component>`. The format of an eval case file gets the version 2, and the checks of the suite name no runbook |

The Investigator prompt then speaks of components in the state `ok`, not of pods that are
"Running and Ready", and it reads the list of runbooks that are mitigations from the
definitions, not from a name in its text. The prompts change, so the evals of every role
that changes run again before the change merges.

### B.7 Where collection runs, and with which identity

| Data | Gathered by | Identity |
|---|---|---|
| Checks `from` `outside` and the `http-json` version, when the core has a path | The core, as today | None: a network request |
| State, restarts, versions, volumes, memory, the other checks, the count of `log-match`, the `job` check | A collector that stays: one on each host, one in each cluster, one in each site for the checks from outside | A local user on a host, or a service account in a cluster, with read rights only. This is the identity `observer` of `docs/PLAN.md` section 6.1: standing and read-only |
| Logs and events for the Investigator | A runner, as the job kind `diagnose` | `debugger`: no standing access, a grant of 15 minutes, the session recorded |

**Why logs do not go through the collector.** A collector sends all the time. It has no
read on request, and nothing to bind a grant to. To send the logs through it, the core
must become a store for the logs of the application, and the rule "the debugger has no
standing access" of `docs/PLAN.md` section 6.1 must end. This design keeps the rule: the
collector sends numbers and states, and a log line leaves a host only in a recorded debug
session. Section B.13 has the alternative.

**From the collector to the core.**

- A collector sends over HTTPS, outbound only, in the OTLP format. This fits a site.
- In a site, a collector on a host sends to the collector of the site, and that one
  sends to the core. A host then needs no path out of the site. The receiver of the
  collector for this format is stable.
- The core receives the data in its own process, with the data library of the collector
  project. It starts no program.
- Each environment has its own token: one for a site, one for a cluster, one for the
  hosts of an environment outside a site. The token is a standing secret that the kit or
  the layer of the platform installs. It is not a credential of the broker, and it gives
  only the right to send.
- The core accepts only data for the hosts, the units, the namespaces and the workloads
  of the approved targets and manifest of that environment, and drops the rest. A
  request has a size limit and an environment has a rate limit.
- The core stamps an observation with its own clock, which the simulator can move. It
  uses the time in the data only to find the age of the data. A collector keeps a queue
  on its disk while the core is not reachable and sends it later. Data that is older
  than a few intervals goes to the history and opens no incident.
- Silence is a state. When no data arrives from a collector for 3 intervals, its
  components and checks are `unknown`.

**The configuration of a collector.**

- The core writes it from a template, the manifest and the approved targets. One value
  comes from the host: the point where the file system of a volume path is mounted. The
  kit finds it and the core checks it against the permitted directory.
- A value of a pack fills only one checked place. No pack value reaches these settings:
  the files or the units that a receiver reads other than those of the manifest, the
  address or the headers of a check, the address that the collector sends to, the
  program of the journal receiver.
- The statements of the transform language of the collector are fixed in the template.
  The pattern of a `log-match` check fills one string in one fixed statement, escaped for
  that string and for `$` (section B.5). The statement reads the message of a log line,
  not the full entry of the journal, which also has the command line of the process.
- The journal receiver starts the program `journalctl` with the unit names as arguments.
  The pattern of a unit name permits no `-` at its start.
- The configuration is a file. It goes to the host or to the cluster with the first
  deployment, a tier T3 change, so a person approves what the collector reads. The remote
  management protocol of the collector project (OpAMP) is not used: its parts for the
  collector are alpha.

**On Kubernetes.** The layer of the platform installs the collectors: one for the cluster,
which reads the state with a role in the namespace of the application, and one on each
node, which reads the statistics of that node. The receiver for those statistics reads
one node only. Its right is for the cluster (section B.4).

**The site runner.** A site still needs a runner for jobs: a plan, an apply, a runbook, a
debug session. It needs a network path to the hosts and outbound HTTPS to the core. The
direction of the protocol fits already: each call goes from the runner to the core with a
token (`internal/runner/client.go:35`). What is missing:

- A runner that stays. Today the core starts a runner for each job, and only as a process
  on its own machine (`internal/launch/local.go:31`). A site runner is enrolled one time,
  has an identity for its site, and asks the core for the jobs of its environments. This
  changes the choice "Core and runners" of `docs/PLAN.md` section 12, which says that a
  runner is short-lived and that the core starts it.
- A time limit for a job that no runner takes.

A site with no outbound path to the core needs the core inside the site, as the local
target has it.

**The debug session and the runbooks on a host.** On Kubernetes three things make the
debug session safe. Each needs an equal on a host:

| Guard | Kubernetes | Host |
|---|---|---|
| The verbs are fixed | The core permits four `kubectl` verbs | The runner has the reads in its code. A helper on the host accepts only the reads `logs` and `events`, and it treats what the runner sends as untrusted input |
| The scope is added by the core | `-n <namespace>` | The hosts come from the approved `targets`. The helper has a list of the units and the log files that it can read |
| The credential is limited and short-lived | A token for a role in one namespace | See the options |

| Option | How | For | Against |
|---|---|---|---|
| 1. SSH certificate (recommended) | The broker signs a user certificate that is valid for minutes, with one principal for the environment and no permission but a forced command. The host trusts the key of the broker, lists the principal, and has a rule for the user that forces the helper and switches off each kind of forwarding | The same on every cloud and in a data centre. It fits the grant model and the `Issuer` interface of the broker. The rule is on the host, so a faulty runner or a wrong certificate cannot pass it | A certificate cannot be withdrawn; it expires, unless each host keeps a revocation list. The host and the broker need the same clock. The broker holds a signing key. To read the journal, the user is in a group that reads the logs of every unit, so the helper must filter by unit |
| 2. The command service of a cloud | AWS Systems Manager Run Command with a document whose parameters have a list of permitted values, and a role that is limited to that document. On Azure, an Automation runbook on a Hybrid Runbook Worker: the script is fixed in the account, and the caller sends parameters and the name of a group of workers | No inbound port. On AWS the audit trail records each command; on Azure the record of the job has the caller and the parameters. It needs no change of the broker. Azure Arc brings the Azure service to a server in a data centre | A full equal on AWS only. On Azure the service does not check the parameters, the caller selects the group of workers, and a worker asks for jobs each 30 seconds. Azure Run Command runs any script that the caller sends, as root. Google Cloud has no command on request: OS policies and patch jobs are not for reads, and OS Login and IAP give a login. The service cuts long output |
| 3. A reporter on the host | A small read-only service on the host. The core reads it over HTTPS | The simplest network model on a cloud | The debug session has no grant and no credential of its own. The core must reach the host, so it does not work for a site |

Only option 1 works for a server in a data centre with no agent of a cloud. The SSH
certificate services of Azure and of Google Cloud cannot take the place of the key of the
broker: their documents show no forced command and no principal that the caller sets.

**The host kit.** A host of an application gets two things: the collector, and the helper
for the debug session. With the users, the trust in the key of the broker and the lists of
the helper, they are the "host kit". The core owns it, as it owns the roles of the
identities on Kubernetes. A pack does not write it.

- On hosts that a layer creates, the layer of the platform installs the kit.
- On hosts that exist, an administrator installs it one time with their own credential,
  at `clanker setup`. `docs/PLAN.md` section 6.4 has the same step for a cloud account.
- The kit comes first, with a configuration that reads nothing and empty lists.
- The configuration of the collector and the lists of the helper come from the manifest.
  They are a part of the first deployment, a tier T3 change, so a person approves them on
  the approval page before a host gets them.

**The identities on a host.**

| Identity | On a host |
|---|---|
| `observer` | The user that the collector runs as. It can read the state of the units, the file systems, the permitted version files and the logs that a `log-match` check counts. It has no certificate: nothing connects to the host for it |
| `debugger` | A user that can run the reads of the helper. Its certificate needs the debug grant |
| `runbook` | A user that can run the commands that the kit permits for the units of the pack that are not shared, for example a restart |
| `applier` | A user for the layer of the application, with a grant for that layer as today |

**Runbooks.** A script gets the credential of the runtime of the components that its
definition names: `KUBECONFIG` for `kubernetes`, as today, and for `systemd` an SSH
configuration file in which each instance is a host alias.

Sources: the documents and the metadata of each component in the repositories of the
collector project at the versions of section B.3, and the specifications of OTLP and
OpAMP; the manual pages `ssh-keygen(1)`, `sshd_config(5)` and `sshd(8)` of OpenBSD; the
manuals of `journalctl` and of the D-Bus interface of systemd; the Kubernetes documents on
the authorization of the kubelet and on good practice for RBAC; the AWS Systems Manager
user guide; the Azure documents of Run Command, Arc, Automation and the sign-in with
Entra; the Google Cloud documents of OS Login, IAP, OS Config and patch jobs.

Not checked: the size and the memory use of the build of the collector; the group that
the journal receiver needs; that the check receivers send one request for each interval;
that sshd permits no difference of the clocks; that the Azure roles limit a principal to
one runbook; that a service account can get an OS Login certificate.

### B.8 The health rules

The rules stay in the core, with the same limits as today. They read the observation.

**Samples.** The rules of today count requests in a sample. A check of the core gives
that directly. A check of a collector gives one result for each interval, so the core
makes a sample from the results of one sample period. The core sets the interval of the
primary check, so that a sample period has 8 results or more, as a sample has today.

| Rule | Today | Proposed |
|---|---|---|
| Canary after an apply | The probe has under 10 % errors of 40 requests | The primary check has under 10 % errors of 40 results. Each other check passes. Each required component is `ok`. Each version that the source gives is the wanted version: one for each instance, or one for the application with `http-json` |
| Incident | Over 20 % errors in 3 samples, when no change applies and no incident is open | The same for the primary check, **or** a required component is `down` or `degraded` in 3 reports of its collector in a row. The two conditions of today stay, so a rollout opens no incident |
| Not reachable | — | A required component is `unknown` for 3 intervals of its collector: an incident with the title "not reachable". A primary check that is `unknown` opens no incident for errors |
| Recovery | 20 of 20 requests succeed | The primary check passes in 20 of 20 results, and each required component is `ok` |

- The canary and the recovery read only data that is newer than the apply or the
  mitigation. The collector sends at its own interval, so the wait is longer than the 90
  seconds of today. The core gives the wait a limit from that interval. When the limit
  ends with too few results, the canary or the recovery fails.
- An observation is the newest data of each collector at a monitor interval. A rule that
  counts reports counts each report of a collector one time.

For a primary check of the kind `job`:

- The canary cannot wait for the next run. It passes on the state of the components and
  the version, and its text says that no run happened since the apply.
- An incident opens when the check fails in one observation: a run failed, or no run
  happened in time.
- The incident is recovered when a later run passes.

A pack does not set a limit of these rules. A limit that a pack can loosen can hide an
incident or pass a faulty release. Section B.13 has the alternative.

### B.9 Mitigation

- A mitigation runbook has exactly one input, `component`, with the components that it
  permits as values. `pack.Load` refuses a mitigation runbook without it, a value that is
  not in `components`, and a value that is a shared component.
- The field `deployment` in the answer of the Investigator becomes `component`.
- `incident_deployment` becomes an optional `incident: {"runbook": …, "component": …}`: the
  proposal when no model gives a diagnosis. Without it, the core proposes nothing and the
  incident goes to a person. This is right for an application of jobs, where a restart
  means nothing. The core no longer has the name of a runbook in its code.
- A runbook definition gets a field `title`: one to five words with a fixed pattern. The
  titles and the write-up use it, not the word "Restart". The description of a runbook is
  free text, so it does not go into a title.

### B.10 The manifest, schema 2

Schema 2 replaces schema 1. The loader reads one schema.

- The first step of section B.14 makes the change, with the Paperboat pack and the test
  pack in the same pull request.
- A later step adds a runtime, a check kind or an optional field to schema 2. A core
  that does not have it refuses the pack, which is correct.
- Schema 2 is for a new environment. A pack cannot change in an environment that runs,
  and the standing approvals name the runbooks of the first start
  (`internal/orchestrator/runbook.go:19`). The table of the health history changes with no
  migration, so an environment of the demonstration starts again.

| Schema 1 | Schema 2 |
|---|---|
| `deployments`, `namespace` | `components`; the layer output `targets` |
| `data_namespace` | An entry of `targets`. It is a fact of the target, not of the application: only a target with its data services in the cluster has one |
| `incident_deployment` | `incident`, optional |
| `debug_commands` | `diagnostics` |
| `health.*` | `checks`, `app_version` |
| — | `volumes` |
| `chart`, `mount`, `build` (required) | `deploy: {"kind": "helm", "chart": …, …}`: the core installs the chart with one application layer for every pack, and puts every deploy file of the pack at `apps/<name>/` of the platform repository, so there is no `mount`. `deploy: {"kind": "layer"}`, where the layer of the pack does all of the deployment, is the path for the host runtime (B.11, B.12) and is not built. `build` is optional |
| `topology.services` | `components`, plus `topology.extra` for nodes that are not components (the load generator, a load balancer) |

The deploy fields of the kind `helm` (issue #148, sections 1.2 to 1.7). The loader checks
them, and the layers of the core use them (`platform/CONTRACT.md`, `40-platform`, `50-app`
and section 4). `apps/paperboat/PACK.md` has the bounds of each field.

| Field | Content |
|---|---|
| `chart` | The main chart. Optional when every release has a record that names a chart |
| `values` | A directory with `values.yaml` and optional `values-<cloud>.yaml` |
| `extras` | A second chart, installed after the main chart |
| `settings` | Typed variables of the layer, each with bounds, a default and the Helm value that it sets |
| `secrets` | Key names of a secret with a random value for each key |
| `inputs` | Values that a person gives at install, such as a licence: a key, a title, the kind `text` or `file`, and a group of alternatives (Part D) |
| `route` | The service, the port, path prefixes, a timeout and a host name on the gateway of the platform |
| `timeout_seconds` | The Helm timeout of an apply, 60 to 1200 seconds, default 300 |
| `workloads_namespace` | A second namespace for the pods that the application starts |

Beside each release note `<version>.md`, a pack can have a release record
`<version>.json`: the chart of the release (an archive of the pack with its SHA-256, or a
chart in an `https://` or `oci://` repository with an exact version and a digest), Helm
values for the release, and `schema_change`. When a pack has records, every release has
one. A pack goes to `packs/<name>/`; `apps/` holds Paperboat only.

The part that changes, for the two applications of section B.11:

```json
"components": [
  {"name": "api", "runtime": "kubernetes", "workload": "paperboat-api", "required": true},
  {"name": "web", "runtime": "kubernetes", "workload": "paperboat-web", "required": true},
  {"name": "worker", "runtime": "kubernetes", "workload": "paperboat-worker", "required": true}
],
"checks": [
  {"name": "ready", "kind": "http", "path": "/api/healthz"},
  {"name": "inventory", "kind": "http", "path": "/api/inventory", "primary": true}
],
"app_version": {"source": "http-json", "path": "/api/version"},
"diagnostics": [
  {"read": "logs", "component": "api", "lines": 30},
  {"read": "events"}
],
"incident": {"runbook": "restart-component", "component": "api"}
```

```json
"components": [
  {"name": "app", "runtime": "systemd", "unit": "ledger-app.service", "required": true},
  {"name": "proxy", "runtime": "systemd", "unit": "nginx.service", "required": true,
   "shared": true, "log_path": "nginx/ledger-error.log"},
  {"name": "export", "runtime": "systemd", "unit": "ledger-export.timer", "required": false}
],
"checks": [
  {"name": "login", "kind": "http", "path": "/login", "primary": true},
  {"name": "app-port", "kind": "tcp", "port": 8443, "from": "host", "component": "app"},
  {"name": "app-errors", "kind": "log-match", "component": "app",
   "pattern": "ERROR|OutOfMemoryError", "limit": 5},
  {"name": "export-ran", "kind": "job", "component": "export", "max_age_hours": 26}
],
"app_version": {"source": "file", "component": "app", "path": "ledger/VERSION"},
"volumes": [{"name": "app-data", "component": "app", "path": "ledger/data"}],
"diagnostics": [
  {"read": "logs", "component": "app", "lines": 60},
  {"read": "logs", "component": "proxy", "lines": 20}
],
"incident": {"runbook": "restart-component", "component": "app"}
```

### B.11 Paper test: two applications through each interface

Paperboat is the example pack. "Ledger" is an invented legacy application on two servers
that exist already in a data centre: a Java service, a proxy that serves other sites too,
and a timer that writes an export at night. The database is on a third server. It has no
health endpoint and no version endpoint. The core runs on a cloud and has no network path
into the data centre.

| Interface | Paperboat | Ledger |
|---|---|---|
| Components | Three deployments | Two services, one of them shared, and one timer |
| Where they run | `targets`: one namespace, from the layer | `targets`: two addresses for each component, as variables of the site layer that a person approved |
| Collector | One in the cluster and one on each node, from the layer of the platform | One on each server, and one in the site for the check from outside |
| Primary check | `GET /api/inventory`, from the core | `GET /login` through the proxy, from the collector of the site |
| Other checks | `GET /api/healthz` | The port of the service on each host; the count of error lines in its journal; the export of the night |
| Running version | `GET /api/version` | The file `VERSION` on both hosts |
| State | Pods ready of pods wanted | Active on 2 of 2 hosts; the last run of the timer |
| Volumes | The volume claims | The file system of the data directory |
| Logs and events | Pod logs and namespace events, in a debug session | The journal of the service and the log file of the proxy for this site, in a debug session |
| Runner | Started for each job | The site runner in the data centre |
| Credential of the debug session | A token for `view` in the namespace | An SSH certificate for the helper |
| Who installs the guard | The broker binds the roles | An administrator installs the host kit at setup |
| Mitigation | `restart-component` with `kubectl rollout restart` | `restart-component` with `systemctl restart` on one host after the other. The proxy is shared, so no runbook can restart it |
| Deployment code | A chart that the layer installs | The layer of the pack copies a package to the servers |
| A full volume | The finding proposes a larger size | The finding goes to a person |

The fields that have a meaning for one runtime only are those that say how a runtime
finds a thing: `workload`, `unit`, `log_path`, `claim`, `path`, and the version sources
`file` and `image`.

Four more invented applications were put through the first draft of this design. The
draft handled none of them without a problem. The table shows what this version does
with each.

| Application | Needed | In this version |
|---|---|---|
| PHP under Apache with MySQL on one machine, deployed as a copy of files | Logs in files; a web server that serves other sites; a database that listens on its host only | `log_path`, `shared`, a check `from` `host`. The deployment must write the version file last |
| Jobs at night with no listener | A primary check with no request; no restart | The check kind `job` as primary; no `incident` |
| Containers of Docker Compose on one host | The state of each container; the image as the version | Not until the runtime `docker` exists (section B.13) |
| Java on an application server behind a load balancer, with a queue, on shared hosts | An incident when one host of two is dead; the shared server | The rule for `degraded`; `shared` |

### B.12 What bare metal in a data centre needs

This section collects what the other sections say for a server that exists already, with
no cloud interface.

| Question | Answer |
|---|---|
| Where do the hosts come from? | Variables of the site layer, approved by a person (B.4) |
| How does the data reach the core? | A collector on each server sends it to the collector of the site, which sends it to the core over outbound HTTPS (B.7) |
| Where do the checks run? | In the collector of the site and in the collectors on the hosts (B.5) |
| Where do the jobs run? | In a site runner with outbound HTTPS only (B.7) |
| What credential does the broker give? | An SSH certificate. No identity service of a cloud is needed (B.7) |
| Who installs the collector, the helper and the trust on the hosts? | An administrator, one time, at setup (B.7) |
| What is the fix for a full disk? | A finding for a person. A disk does not grow from a variable (B.6) |
| What does the core do when the site is not reachable? | The states are `unknown`. An incident "not reachable" opens, and no incident for errors. The collectors keep their data and send it later (B.7, B.8) |

Three things must exist before a pack can deploy on such servers, and this design does
not define them:

- A fifth target in `platform/CONTRACT.md` for hosts that exist, with its own conformance
  suite. The contract of today assumes a cloud or a cluster in its state backends, its
  identities and each of its six conformance checks.
- An application layer that the pack brings, `deploy: {"kind": "layer"}` (B.10). For
  Kubernetes the core brings one application layer for every pack; the host runtime
  needs the layer of the pack (`docs/PLAN.md` section 5.7, "Not built").
- A source for packages inside a site whose hosts have no outbound path.

### B.13 Decisions for the owner

Decided:

| Decision | Choice |
|---|---|
| What gathers the standing data | **Chosen 2026-11-20 by the owner:** the OpenTelemetry Collector, with a configuration that the core writes (B.3) |
| Charts of runtime health | **Chosen 2026-11-20 by the owner:** charts of load, CPU, memory, disk space, network and disk operations for each host and node (B.16) |
| Where the series of the charts are | **Chosen 2026-11-20 by the owner:** a bounded table in the database of the control plane. This document recommends no extension of PostgreSQL for it (B.16) |
| Detectors on those series | **Chosen 2026-11-20 by the owner:** not now. The first version has charts only |

Open:

| Decision | Recommended | Alternative |
|---|---|---|
| The logs of the application | The collector sends no log line. The Investigator reads logs in a debug session under a grant (B.7) | The collector sends all logs to the core. The core becomes a store for logs, the helper on the host is not needed, and the rule "no standing access for the debugger" ends |
| The collector on Kubernetes | The same collector there too, in the layer of the platform, so that one path gives the observation | The code of the project reads the cluster, and the collector is for hosts only |
| Where `log-match` counts | In the collector on the host; the pattern is in its configuration (B.5) | No `log-match` check |
| The configuration of a collector | A file in the first deployment, approved by a person (B.7) | The remote management protocol of the collector project, when its parts are stable |
| Access to a host for a debug session and a runbook | An SSH certificate from the broker and the host kit (B.7, option 1) | AWS Systems Manager for hosts on AWS and an Azure Automation runbook for hosts on Azure, with the certificate for the rest |
| The runner of a site | A runner that stays, is enrolled one time and asks the core for jobs (B.7) | A runner that an administrator starts for each job |
| Who installs the host kit on hosts that exist | An administrator, at `clanker setup` | The first deployment, with a credential that the administrator gives for that one job |
| Runtimes after Kubernetes | `systemd` first, then `docker` for containers on a host with no orchestrator | Only `systemd`. Windows services are not in this design |
| Health limits | Fixed in the core (B.8). A pack sets only what one check is | A pack sets the limits of the rules inside a range that the core gives |
| The version source `layer` | Permitted, and shown on the approval page and in each canary | Refused: each pack must have a version that the core can read |
| Schema change | Schema 2 replaces schema 1, for new environments (B.10) | A migration of an environment that runs |
| Hardware of a server (disks, the RAID, power, the management controller) | Not in this design. No detector uses it, and it belongs to the platform | Receivers of the collector for it, as a part of the target for hosts that exist |
| Data from a monitoring system that the application has already | Not in this design | The collector reads it: it has receivers for the common formats |
| Where the text is that says when a mitigation fits | In the prompt of the core, in general words, while a pack has one kind of mitigation | A checked field of the runbook definition |
| Names of the fields of the observation | The names of this document. No public convention has this record: OpenTelemetry has names for the identity of a service, a host and a pod, and no values for health. The health check format of the IETF is a draft that expired in 2022 | The OpenTelemetry names for the identity fields, when the record goes to another system |

### B.14 Build order

Each step is one pull request or a few, and each leaves Paperboat working.

1. **Components, on Kubernetes only.** Schema 2 with `components`, `incident`,
   `diagnostics`, `checks` of the kind `http`, the `http-json` version and `deploy` of the
   kind `helm`. The output `targets` in the layer `40-platform`, and the rights of the
   identities from it. The job type carries reads. The Investigator, the eval cases, the
   checks of the eval suite and the recorded answer of the Investigator change to
   components. The evals run again.

   In this step the core puts two reads of its own before the reads of the pack in a
   debug session on Kubernetes: the state of the pods and of the deployments. The
   observation of step 2 takes their place.

   Built so far: the manifest of schema 2 with `components`, `incident`, `diagnostics`,
   `checks`, `app_version` and `deploy`, and the code of the core that reads it. The
   job of a debug session carries reads, and the runner makes the commands. The
   namespaces are not in the manifest: the layer `40-platform` has the output `targets`,
   and the debug session and the rights of the identities read it. On Kubernetes the
   output is a map with the key `application` for the namespace of the components and
   the key `data` for the namespace of the data services; a list for each component
   comes with a runtime on hosts. The runbooks, the prompt of the Investigator and the
   eval cases name components now. A mitigation runbook has a `title` and the one input
   `component`, and the prompt gets the components and the mitigation runbooks of the
   pack through placeholders. The evals of the Investigator ran with the live models
   after the change of the prompt, with the same scores as before.

   The approval page has no own display of the targets. On Kubernetes the targets come
   from the variable `app_name` of the layer `40-platform` and from the code of the
   layer `30-data`, and a change of either is a change of the platform repository, which
   the approval page shows as a diff and a plan. An own display comes with the runtime
   on hosts, where the targets are a list of addresses. With this, step 1 is complete.
2. **The collector on Kubernetes.** The build of the collector. The endpoint of the core
   and the observation. The generator of the configuration. State, versions and volumes
   of Paperboat. The health history by name. The storage detector reads real samples.
   Built so far: the record and the state rules for Kubernetes in `internal/observation`.
   The core has the endpoint `POST /otlp/v1/metrics` for OTLP in JSON with one token for
   each environment, reduces the state metrics of the deployments, the pods and the
   containers to the record, keeps the newest record of each environment and shows the
   state of each component in the topology view. A record with no new data for 60 seconds
   has each state `unknown`. The record has no checks and no volumes yet, and the version
   of an instance is the tag of its image. On 2026-11-25 the collector in the kind cluster
   of the local target sent to this endpoint at `host.docker.internal` while the core
   listened on `127.0.0.1:7070`, and the record of the environment was fresh. An image
   `<repository>:<tag>@sha256:<digest>` gave the tag as the version of the instance.
3. **The rules of B.8**, the `tcp` check, the `image` version, the state `unknown`.
   Built so far: the `image` version for `kubernetes`.
4. **The site runner.** Enrolment and the jobs of a site.
5. **Access to a host.** The certificate in the broker, the host kit with the collector
   and the helper, and a test machine that runs systemd.
6. **Hosts.** The receiver of the project, checks from a site and from a host,
   `log-match`, `job`, the `file` version, and a second example pack on that machine. This
   step needs the target for hosts that exist and the layer of that pack (section B.12).
7. **The `docker` runtime**, with the receiver of the collector for containers, which is
   alpha.

Part E (decided 2026-12-03) is the runtime `systemd` on hosts that a layer makes on AWS.
With it, steps 4 and 5 are not needed for those hosts: the runners are in the VPC, and AWS
Systems Manager is the access. They stay for hosts in a site.

The charts of section B.16 come in two parts. The table, the read of the API and the
panel for the nodes of Kubernetes come after step 2. The charts for hosts come with
step 6.

### B.15 Not in this design

- Two packs on one host, and a new version of a pack for an environment that runs
  (`docs/PLAN.md` section 5.7, "Not built"). Part C has several packs in one environment
  on Kubernetes.
- The scenes of the simulator, which are about Paperboat.
- Traces, and metrics of the application other than the checks: the depth of a queue, the
  heap of a Java process, a pool of connections. The collector can gather them; no
  detector reads them.
- The state of a load balancer that is hardware, and of its members.
- Jobs of plain cron with no unit. A pack needs a timer.
- An application server that starts its own managed servers, for example with a node
  manager.
- The hardware of a server, the installation of its operating system, and the end date of
  a certificate.
- Windows hosts.
- The nodes of the platform in the topology view for a target with no cluster.

### B.16 Runtime health in the dashboard

**Decided 2026-11-20 by the owner:** the dashboard shows the runtime health of each host
and each node as charts. The data is in a bounded table of the database of the control
plane. The first version has charts only: no detector reads this data.

This changes one statement of the first version of this design, that the core is no
store for metrics. The core now keeps one more thing than the observation: a fixed list
of series for each host and node. It is still not a general store: a pack adds no series,
and the core drops each metric that is not in the list.

**The series.** They are for a host or a node, not for a component.

| Series | On a host | On a node of Kubernetes |
|---|---|---|
| Load: the average of 1 minute, and the number of CPUs | Receiver `hostmetrics`, scraper `load` | The same scraper, in the collector of the node |
| CPU: the part that is in use | Scraper `cpu` | Receiver `kubeletstats`, or the scraper `cpu` |
| Memory: used and total | Scraper `memory` | Receiver `kubeletstats`, or the scraper `memory` |
| Disk space: used and total, for each file system | Scraper `filesystem` | Receiver `kubeletstats` for the file system of the node |
| Network: bytes in and out for each second, and errors | Scraper `network` | Receiver `kubeletstats`, or the scraper `network` |
| Disk operations: reads and writes for each second | Scraper `disk` | Scraper `disk`. The receiver `kubeletstats` has no such metric |

- The receiver `hostmetrics` is beta. In a container it reads the host through a mount of
  the file system of the host, so the collector of a node needs that mount, read-only.
- The collector sends the network bytes, the disk operations and the CPU time as counts
  that grow. The core stores the rate between two reports.
- The network is the sum of the interfaces without the loopback interface. The disk
  operations are the sum of the devices. Disk space is for each local file system, 16 for
  each host at most.
- These are settings of the configuration that the core writes already. No value of a
  pack is in them.

**The table.** One row is a time, an environment, an instance, a series and a value.

| Level | One point for each | Kept for |
|---|---|---|
| Raw | Minute | 48 hours |
| Rollup: the average and the maximum | 5 minutes | 30 days |

- With 20 instances and 15 series, the raw level has under 1 million rows and the rollup
  under 3 million. The core makes the rollup and removes old data.
- The limits are in the core: the list of series, the number of instances of an
  environment (those of the approved targets), and the two periods.

**PostgreSQL needs no extension for this.**

- The table is partitioned by day with the partitions that PostgreSQL has itself. The
  core makes the partition of a day before it writes the first row of that day, and drops
  the partition that is too old. The clock of the core can jump in a demonstration, so
  the core does not make partitions on a schedule. To drop a partition costs almost
  nothing; to delete rows leaves work for the database.
- The time column is a timestamp, not text as in the tables of today, so that the
  partitions work.
- An extension for time series (TimescaleDB) can do the partitions, the rollup and
  compression itself. The design does not use it: a managed database of a cloud does not
  always offer it, and the control plane must run on each target with the same database.
  Not checked: which managed services offer it today.
- An extension that makes partitions on a schedule (`pg_partman`) is not needed, because
  the core does that work.

**The dashboard.** The API gets one read: the series of an environment between two times,
at the level that fits the range. The dashboard has a chart library already
(`@carbon/charts-react`) and a health chart on the overview page
(`web/src/pages/overview/HealthChart.tsx`).

- A panel "Runtime" for each environment, with one row of small charts for each host or
  node: load, CPU, memory, disk space, network, disk operations.
- The charts show the marks of the work items of the timeline, so that a person sees a
  change of memory or of load beside the deployment that came before it.
- A host or a node with no data in time shows a gap and the state `unknown`, not a zero.

**The Investigator.** The observation of a debug session gets the last hour of the series
of the hosts or nodes of the application. They are numbers, so they need no scrub.

**Later, not in this version.**

- Detectors on these series, for example for memory that grows.
- Series for each component: the CPU and the network of one unit or one pod need more
  receivers, and the disk operations of one pod have no source in `kubeletstats`.
- A copy of the data to a monitoring system that the site has already.

## Part C — Several packs in one environment

**Decided 2026-12-02 by the owner (issue #315):** an environment runs several packs side
by side. This replaces the rule "one pack for each environment for now" of 2026-11-25. The
first use is an environment on AWS that runs Paperboat and adds JupyterHub and Coder. Part C
is the design. Section C.11 gives the build order.

### C.1 The model

- **The catalog** is the list of packs that a core can install: each directory with a
  `pack.json` below `apps/` and `packs/` of the source files that the core carries, and the
  pack of `--pack`. The core finds the directories by a listing, so a new pack (Posit
  Connect, #316) needs no change of the code. The released binary carries `packs/` too.
  The core loads and checks each pack at its start. A pack that fails the check is not in
  the catalog, and the log says why.
- **The installed packs** of an environment are rows of a new table: the environment, the
  name, the place in the order of installation, the version and the SHA-256 of the pack,
  its origin, whether the core gave it a host name (section C.3), and the time and the work
  item of its installation. A row exists from the moment the files of the pack are on
  `main` of the platform repository: at the seed of a new environment, or when the pull
  request of an addition merges. The pull request of a removal deletes the row when it
  merges.
- **Names that the packs of one environment cannot share:** the name of the pack, the
  variables of the layer (`version_variable` and each setting), `url_output` and
  `releases.repository`. An addition that would share one is refused with the name of the
  pack that has it. A pack keeps the names of its manifest, so Paperboat keeps the names
  that the state and the database of a live environment hold. The packs of this repository
  get distinct names: `url_output` of Coder and JupyterHub becomes `coder_url` and
  `jupyterhub_url`. A test checks that each pack of the catalog fits beside every other.
- The runbooks of a pack are in a directory of their own (section C.8), so two packs can
  each have `restart-component`.

### C.2 The layers

| Layer | Shared by the packs | For each pack |
|---|---|---|
| `40-platform` | The gateway, Envoy, the collector, the namespace `clanker-platform` | The module `module.platform.module.pack["<name>"]`: the namespace `<name>`, the namespace `<name>-workloads` when the pack asks for it, the claim `<name>-shared`, the database role and the database, the Secret `<name>-db`, the release `<name>-database` that drops the database on removal, the binding of the collector, and on AWS the roles of the runbook and debugger identities |
| `50-app` | `main.tf` with the providers and the inputs of the platform | The generated file `app-<name>.tf`: the variables of the pack, `module "app_<name>"` (`modules/shared/app`) and its two outputs. Its lines in `terraform.tfvars` |

`40-platform` reads two lists in its `terraform.tfvars`: `packs` (the names, in the order of
installation) and `workloads_namespaces`. They replace `app_name` and `workloads_namespace`.
Its output `targets` becomes a map from the name of a pack to the namespaces of that pack.

**Choice: one state for `50-app`, with one module for each pack.** The other choice was one
state for each pack. One state wins because:

- The layer is the unit of the plans, the grants, the identities and the state key
  `<env>/<layer>.tfstate`. On AWS the applier role of `50-app` can write only the key of its
  layer (`platform/modules/aws/agent-identities/policies.tf`). A state for each pack needs a
  new key and new rights for each addition, and only the installer can apply those rights.
- The live environment keeps its state. A `moved` block in the generated file of the first
  pack takes `module.app` to `module.app_<name>` in the plan, with no change of a resource
  (section C.9). A state for each pack needs a move of that state to another key.

**Blast radius.**

- A plan of `50-app` has the whole layer. When the diff of a work item changes only files of
  packs, the work item has those packs (`WorkItem.Packs`), and the core checks its plan: a
  change of an address outside the modules `module.app_<name>` of its packs fails the plan.
  So the apply of the saved plan of an upgrade of one pack cannot change another pack. The
  same check guards the plan of `40-platform` of an addition or a removal: it may change
  `module.platform.module.pack["<name>"]`, the roles of the pack on AWS and the
  configuration of the collector, which lists the namespaces of the packs.
- A change of shared code (a stack file other than the files of a pack, or
  `modules/shared/app`) may change every pack, and the check after the apply checks each.
- Targeted plans (`-target=module.app_<name>`) were tried on kind and are not used: the
  apply of a targeted plan left the version output of the new pack out of the state, so the
  check after the apply found no version to compare. A plan of the whole layer reads every
  pack and fetches the remote chart of each, so a chart repository that does not answer
  stops the plans of every pack.
- The generated file of a pack names the objects that `40-platform` makes for it
  (`<name>`, `<name>-db`, `<name>-shared`, `<name>-workloads`), so the plan of `50-app` of
  an addition is made before `40-platform` applies the new pack.
- The cost of one state: the state lock and the rule of one open work item for each layer
  make the changes of all packs wait for each other. An addition of Coder, with a Helm
  timeout of 900 s, makes a rollback of Paperboat wait.

The files of a pack, by which the core finds the packs of a diff:

- `apps/<name>/` of the platform repository and everything below it;
- `platform/stacks/<cloud>/50-app/app-<name>.tf`;
- the lines of its variables in `platform/stacks/<cloud>/50-app/terraform.tfvars`. The core
  compares the lines of the two commits; a changed line of a variable of the core is
  shared code.

### C.3 Routes

The gateway has one listener. Each pack has one HTTPRoute in its own namespace.

- The first pack of an environment whose manifest asks for no host name keeps the route of
  today: no host name. It gets each request that no other route claims, so its address is
  the address of the gateway: `http://localhost:8088` on the local target, the load
  balancer on a cloud. That is Paperboat in each environment that runs today.
- Every other pack routes by the host name `<name>.<app_domain>`, and with `wildcard` also
  by `*.<name>.<app_domain>`, also when its manifest asks for no host name. The core
  decides this when it adds the pack and keeps it in the row of the pack, so the removal of
  a pack never changes the route of another one. Two packs never share paths on one host
  name.
- A target with no `app_domain` can have one pack. An addition there is refused: "this
  environment has no domain for the host names of applications".
- On the local target the domain is `127-0-0-1.sslip.io`: JupyterHub is at
  `http://jupyterhub.127-0-0-1.sslip.io:8088`.
- On AWS the domain is the host name of the dashboard, `src-<env>.<zone>`, in the public
  zone of the installation: JupyterHub is at `http://jupyterhub.src-<env>.<zone>`. The owner
  chose this on 2026-12-03 (#330). The home stack gives the layers `dns_zone_id` and
  `app_domain` in `CLANKER_AWS_LAYER_VARIABLES`, from its input `zone_id` and the zone that
  it reads, never from the repository; the installer gives the same two to `00-bootstrap`.
  `40-platform` makes one alias A record `*.<app_domain>` for the internal load balancer of
  Envoy, and outputs `app_domain`. The records of the dashboard and of the IdP in the zone
  stay the installer's. The boundary of the agent roles and the policy of
  `applier-40-platform` allow a change of that one record name in that one zone and no
  other (`platform/stacks/aws/README.md`). The addresses are plain HTTP on the internal load
  balancer: they answer inside the network only.
- A person finds each address on the Overview of the dashboard: each installed pack shows
  its URL, the output `url_output` of `50-app`, as a link. The API gives it too.

### C.4 Secrets and isolation

Isolated between the packs:

- Each pack has its own namespace. The Secrets `<name>-db`, `<name>-generated` and
  `<name>-inputs` (the inputs of a person, #316, and the generated inputs, #325) are there. The pods of a pack run with service
  accounts of its namespace, which have no right in another namespace.
- Each pack has its own database role, which is not a superuser, and its own database.
  `PUBLIC` cannot connect to the database, so the role of another pack cannot.
- An HTTPRoute can send requests only to a Service in its own namespace: the platform makes
  no `ReferenceGrant`.
- A debug session and a runbook get the namespace of the pack that the work item names.
  The core adds it; a pack cannot choose it.

Shared, and not isolated:

- The identities of the core are those of the environment, not of a pack. The applier of
  `50-app` has the role `admin` in the namespace of every pack, so the chart of one pack
  could write objects into the namespace of another. The runbook identity has its rights
  in each pack namespace, including exec into the data pod `<name>-data-0` of each pack
  that has one (`platform/CONTRACT.md` section 4), so a script of one pack could name
  another namespace. The
  approval of the addition (tier T3) is the approval of the chart and the runbooks of the
  pack, as the first deployment is for the first pack today.
- No network policy separates the namespaces: a pod of one pack can open a connection to a
  Service of another pack.
- Identities for each pack (on AWS a role for each pack and layer) and network policies
  between the packs are not in this design.

### C.5 Lifecycle

Each step is a work item with a pull request on the platform repository. A work item has
the list of the packs that it changes, from its diff.

| Step | Work item | Pull request | Layers | Tier |
|---|---|---|---|---|
| Add | Kind `pack-add`, "Add <title>" | The deploy files of the pack below `apps/<name>/`, `app-<name>.tf`, its lines in `terraform.tfvars` of `50-app`, and its name in `packs` (and `workloads_namespaces`) of `40-platform` | `40-platform`, then `50-app` | T3: the first deployment of a pack is the approval of the pack |
| Upgrade | The release detector of each pack, as today | One line: the version variable of the pack | `50-app`, the module of the pack | The policy, as today |
| Roll back | After a failed verification, as today | The line back | `50-app`, the module of the pack | As today |
| Remove | Kind `pack-remove`, "Remove <title> and its database" | Takes away what the addition brought | `50-app` first, then `40-platform`: the Helm releases go before the namespace and the database | T3 |

- **Add.** The person chooses a pack of the catalog that is not installed. The core checks
  the names (C.1) and the route (C.3) before it opens the pull request. After the apply, the
  pull request merges and the core writes the row of the pack, puts its runbooks into
  `jobs/<name>/` of the runbooks repository, makes its releases repository with the note of
  its first release, and commits the new release tree on `upstream` (section C.8). The
  verification runs the checks of the new pack, with the wait of a first deployment. A
  failed verification is not rolled back: the rollback of an addition is a removal, which
  drops a database. The work item ends `Failed`, and the person removes the pack with a
  work item.
- **Upgrade and roll back** are those of today, for one pack. The verification runs the
  checks of that pack. A record with `schema_change: true` still stops an automatic
  rollback.
- **Remove.** The database role and the database are dropped by the pre-delete hook of the
  release `<name>-database` in `40-platform`: a Job with `psql` as the administrator runs
  `DROP DATABASE <name> WITH (FORCE)` and `DROP ROLE <name>`. Helm waits for the hook, and a
  failed hook fails the apply, so the database is never gone while its row stays. The
  approval page says that the data goes, and names the backup runbook of the pack when it
  has one; the core does not run it. After the apply the core deletes the row, the runbooks
  of the pack and their standing approvals, and commits the release tree without the pack
  on `upstream`. The releases repository of the pack stays, as history. The verification
  runs the checks of every other pack. A pack can be added again after its removal: it gets
  a new role, a new database and a new password.
- A change of shared code verifies every pack.

### C.6 Verification and health of each pack

- The monitor probes each installed pack at each interval, at the URL of the pack. The
  table of the health samples gets a column for the pack.
- The check after an apply runs the checks of the packs of the work item (C.5), each at the
  URL of its pack, with the rules of section B.8 for each pack.
- The incident detector reads the samples of each pack apart. An incident names the pack in
  its title and in its detail: "JupyterHub fails 9 of 20 hub requests". The recovery reads
  the samples of that pack.
- The collector of the environment reads the namespace of each pack. The core makes one
  record of section B.6 for each pack from the points of its namespace.
- A snapshot has the version that runs of each pack. The version posture of the dashboard
  has one row for each installed pack.

### C.7 The detector and the Investigator

- The release detector reads the releases repository of each installed pack, and its
  findings name the pack. The key of a finding has the version variable, which is unique in
  the environment.
- An incident finding has the name of the pack. The Investigator gets that pack: its
  components and mitigations in the prompt, the reads of the debug session in its
  namespace, and its eval cases. The key of a recorded answer of the replay mode starts
  with the name of the pack, as today.
- The drift detector plans the whole `50-app`, so a drift of any pack shows.

### C.8 The repositories of the forge

The platform repository:

```
platform/apps/<name>/                           deploy files of each installed pack
platform/stacks/<cloud>/40-platform/terraform.tfvars
                                                packs = [...], workloads_namespaces = [...]
platform/stacks/<cloud>/40-platform/moved.tf    generated: the moves of the first pack
platform/stacks/<cloud>/50-app/app-<name>.tf    generated: one file for each pack
platform/stacks/<cloud>/50-app/terraform.tfvars the lines of the core and of each pack
```

- The runbooks repository has the runbooks of each pack in `jobs/<name>/`. A runbook is
  named by its pack and its name in the API (`/runbooks/{pack}/{name}`), the kind of the
  work item of a run (`runbook:<pack>/<name>`), the standing approvals and the audit log,
  and a run gets the namespaces of its pack. The pull request of an addition shows the
  runbooks of the pack below `apps/<name>/runbooks/`, and when it merges the core commits
  those files, at the commit that the T3 approval covered, to `jobs/<name>/`. When the
  merge of a removal leaves no environment of the core with the pack, the core takes its
  runbooks away and drops their standing approvals. An added pack has no standing
  approval: its mitigations wait until a person signs one on the Runbooks page.
- **The update of the runbooks (#378).** A release brings the runbooks of each installed
  pack, at the version of the release, as it brings the platform code: the release tree of
  the runbooks repository is `runbooks/` of the source files, with the approvals file of
  the setting of the start, and `jobs/<name>/` of each installed pack. It has its own
  branch `upstream` and its own pull request "Update the runbooks and the policies to
  release X" from `platform-update/<release>-<commit>`, merged with `main` by the three-way
  merge. Its work item has the kind `runbooks-update`; a person approves it
  (`runbooks/README.md`, "A change of this repository"). An addition or a removal also
  records the release tree of the runbooks on `upstream` of that repository, so the next
  release merges the changed runbooks of a pack with no conflict. A repository from
  before #378 gets `upstream` at the head of `main` at the start, after the move of C.9:
  only the core wrote to that `main` until then.
- Each pack has its own releases repository, `releases.repository`.
- **The update of the platform code (#258)** builds the release tree from the source files
  and the files of every installed pack, in the order of installation, not from the pack of
  the start. When an addition or a removal merges, the core also commits that tree, for the
  release that runs, on `upstream`, and makes that commit a parent of `main` with a commit
  that keeps the files of `main`. So the next release merges the changes of its templates
  into the files of every pack from that commit, without a conflict. A file of a pack that
  `main` holds as a release gave it takes the content of the new release, also when the
  addition wrote it without its executable bit (#395). A release whose merge with `main`
  changes nothing and has no conflict opens no pull request, so a start after an addition
  opens none. When the pull request of the release that runs is still open at the
  addition, the next start opens a new one: the record keeps the older copies on `main`,
  and the new pull request brings the copies of the release.

### C.9 Migration of an environment with one pack

The first start of the new core in an environment that runs one pack:

1. The environment has no row. The pack of the start (the one of `--pack`, or the one in
   `apps/`) becomes the first installed pack, with no host name of its own when its
   manifest asks for none. Paperboat thus keeps `http://localhost:8088` and the address of
   the load balancer.
2. The runbooks of that pack move from `jobs/` to `jobs/<name>/` in a commit of the core,
   and its standing approvals and the work items of its runs get the name of the pack. A
   later start changes nothing. A run that waits for a decision during the start keeps the
   commit of its request, in the old layout: it fails when it starts, with the reason, and
   runs again from the head. Its health samples get its name. A pack other than the first
   that the environment had before gets its runbooks from the pull request of the update
   of the runbooks (C.8, #378), with the other runbooks and policies of the release.
3. The release tree has the new layout, so the start opens the pull request "Update the
   platform code to release X" of #258. It changes:
   - `40-platform`: `packs = ["<name>"]` replaces `app_name`, and `moved.tf` moves each
     resource of the pack into `module.platform.module.pack["<name>"]`; on AWS also the
     roles of the identities.
   - `50-app`: `app-<name>.tf` replaces `app.tf`, with
     `moved { from = module.app, to = module.app_<name> }`; `outputs.tf` loses
     `release_revision`, which nothing reads.
4. Both layers have state, so the work item plans both, without targets. The plan of
   `50-app` has 0 to add, 0 to change and 0 to destroy: only moves. The plan of
   `40-platform` has only moves and one addition, the release `<name>-database` of the drop
   hook, which holds no Kubernetes object. `random_password.database` and the Job of the
   database move with their values, so the password does not rotate and the Job does not
   run again.

The check of the migration: apply the code of `main` of before on kind, start the new core
on the same data, and check the plans of its update pull request.

### C.10 Wizard, dashboard and API

- **Wizard.** The first install of the local target lists the catalog, and the person
  chooses one pack or more. The first chosen pack that asks for no host name gets the
  address of the gateway. On AWS the core starts with the pack that it carries in `apps/`,
  and a person adds the others in the dashboard once `40-platform` has its domain (C.3).
- **Dashboard.** "Add an application" lists the packs of the catalog that are not
  installed: the title, the description, the version of the pack, its first release, and
  what it needs: a host name of its own, a namespace for the pods that it starts, a
  database, and the values that a person gives, such as a licence key (#316). An addition
  that cannot work, for example a second pack on a target with no domain, shows the reason
  and cannot start. The Overview shows each installed pack with its health, the version
  that runs and its address, and a button to remove it. The version posture has a column
  for each pack.
- **API.** `GET /api/v1/packs?env=` (the catalog), `GET /api/v1/environments/{env}/packs`
  (the installed packs with the URL, the version and the health of each),
  `POST /api/v1/environments/{env}/packs` (add, approvers and admins) and
  `DELETE /api/v1/environments/{env}/packs/{name}` (remove, approvers and admins). The two
  last ones return the work item (`docs/API.md`).

### C.11 Build order

1. The model, the catalog, the layout of the forge, the layers `40-platform` and `50-app` for
   several packs on the four targets, and the migration. Checked on kind with two packs.
   Built (#322).
2. The work items of each pack, the verification and the health of each pack, the detector
   and the Investigator. Built (#329): the addition and the removal, the scope of a change,
   the check after an apply, the health samples, the observation and the release and
   incident checks of each pack, the debug session in the namespace of the pack of an
   incident, and the pack endpoints of the API. The runbooks of each pack in
   `jobs/<name>/`, those of an added pack, and the mitigation of an incident of any pack
   with a runbook of that pack: built (#371).
3. The dashboard, the wizard and the API documents. Built (#331).
4. Host names on AWS (C.3, #330): the record `*.src-<env>.<zone>`, which the owner
   approved on 2026-12-03, and the rights for that record only. Built (#351).

Not in this design:

- A new version of a pack for an environment that runs it (`docs/PLAN.md` section 5.7).
- Identities and network policies for each pack (C.4).
- Two packs on one host, for the runtime on hosts of part B.

## Part D — Inputs that a person gives at install

**Decided 2026-12-02 by the owner (#316):** a pack can need a value that only a person has,
such as a licence. The person gives it when the pack is installed. It is an encrypted
secret of the environment, and never in the repository, a plan, a log or an audit event.
The scrubber hides it.

### D.1 The manifest

`deploy.inputs` lists 1 to 4 inputs (`apps/paperboat/PACK.md`). Each has a key, a title for
a form, the kind `text` (one line, pasted), `file` (a text file) or `generated`, and
optionally a group. Each input that a person gives needs a value, but one input of a group
is enough. The licence of Posit Connect is a key or a file, and the password of its first
administrator is generated:

```json
"inputs": [
  {"key": "license-key", "title": "Licence key", "kind": "text", "group": "license"},
  {"key": "license-file", "title": "Licence file", "kind": "file", "group": "license"},
  {"key": "admin-password", "title": "Admin password", "kind": "generated"}
]
```

A generated input (#325) is a password that the core makes, with no setting and no group.
Its value is HKDF-SHA256 of the signing key of the broker with the name of the pack and the
key of the input, 32 characters of base64 for URLs (`internal/packinputs`). The signing key
is already a secret of the environment (`broker.key` of the data directory on the local
target, the parameter `CLANKER_SIGNING_KEY` on AWS), so the core stores no copy and makes
the same value at each start. On AWS the core can read its parameters but not write them,
so it could not keep a random value there. A generated input is no need: it never stops a
start, and "Add an application" does not list it. A person reads it with `clanker password
--pack <name>` (from `broker.key`, or with `--cloud aws --env NAME` from the state of the
home stack on this machine), or as an admin in the Applications panel of the Overview
("Show the sign-in of <title>": a password field with Show and Copy), through
`POST /api/v1/environments/{env}/packs/{name}/credentials`, which writes the audit event
`pack.credentials_read` without the value.

The shared password of JupyterHub is a generated input too (`shared-password`, #382): every
user signs in with it, and the hub reads it from `jupyterhub-inputs` at each start. nginx
reads its secret only to show the wiring, and Paperboat has none.

Coder (its first user) and Keycloak (its temporary administrator) have the generated input
`admin-password` too (#387). Each application stores a password in its own database at its
first start and does not read a Secret again, and a person can change it there. So:

- The application starts with a random first password of `deploy.secrets`, as before.
- A Job of the extras chart of the pack runs after each install and upgrade. When the first
  password still signs in, it sets the password of the core through the API of the
  application. When the password of the core signs in, or neither does, it changes
  nothing. A new install and an install from before #387 take the same steps.
- The input has a `sign_in` in the manifest: the request that signs in with the value. At
  each read of `POST .../packs/{name}/credentials` the core sends it to the address of the
  pack. The answer holds the value only when the application lets the user in, and then
  names the user. A refusal (400, 401 or 403) answers 409 and a status that the core cannot
  read (no answer, a redirect, another status) answers 502, both without the value.

**A password that a person changed** stays. The dashboard does not show the value of the
core for it, and no apply sets it back. A person who changes the password of an
administrator means it; an apply that set it back would undo that without a word and would
give the account to every admin of the core again, and Keycloak tells a person to remove
its temporary administrator, which a Job must not make again. The Job can prove that a
password is one that the platform gave only by a sign-in with it, and only the check at the
read sees a change after the last apply. To give the account back, a person sets the
password to the value of `clanker password --pack <name>`, which prints it without a check.
`packs/coder/PACK.md` and `packs/keycloak/PACK.md` have the steps, the move of an install
from before #387, and why the Jobs do not use `coder reset-password` or
`kc.sh bootstrap-admin`. Posit Connect has no `sign_in`: the dashboard shows its value
without a check.

`clanker pack validate` prints each need and its settings. CI validates every pack with no
secret, so the loader checks only the form of the field, not the values.

### D.2 Where a value is, and where it is not

| Step | Where the value is | Where it is not |
|---|---|---|
| Store | The setting `CLANKER_PACK_<NAME>_<KEY>`: `secrets.env` of the data directory on the local target, not encrypted (the wizard writes it with mode 0600); a SecureString parameter with the KMS key of the core on AWS. A file is in base64. A generated input has no store: the core makes it from the signing key | The repository, the forge |
| Core | Its environment. At the start it checks each need and gives the value, its base64 form and each line of a file to the scrubber | An error message. The log of a job specification prints the names of its variables only |
| Job | The variable `TF_VAR_pack_inputs`, which `40-platform` declares as ephemeral | The plan file, `tofu show`, the state. These hold `pack_inputs_revision`, an HMAC of the values with the signing key of the broker, which changes when a value changes |
| Cluster | The Secret `<name>-inputs` in the namespace of the application, written with the write-only argument `data_wo` of `kubernetes_secret_v1` | The Helm releases: the chart reads the Secret by name |

Why `40-platform` and a write-only argument:

- `40-platform` has the Kubernetes provider and makes `<name>-db` already. The application
  layer has only Helm.
- The write-only argument `set_wo` of the Helm provider merges its values only when its
  revision grows. Any other upgrade of that release renders the chart without them, and
  the Secret would go.
- A sensitive variable that is not ephemeral is in the plan file.

### D.3 Without a value

The core does not start: `clanker up --pack packs/connect` with no licence stops before it
starts a container, with this message:

```text
clanker: the pack connect (Posit Connect) does not install without its inputs. Set
CLANKER_PACK_CONNECT_LICENSE_KEY (Licence key) or CLANKER_PACK_CONNECT_LICENSE_FILE
(Licence file, the file in base64). On the local target put each setting in secrets.env of
the data directory, a file that is not encrypted and that only its owner can read (mode
0600), as the other secrets of the core there; on AWS make it a SecureString parameter
below the parameter path of the control plane
```

In the layer, a revision without inputs stops the plan.

### D.4 A new value

`40-platform` has the output `pack_inputs_revision`, the revisions that its last apply wrote
into the Secrets. At each start, after it read its settings, the core compares the revision
of each installed pack with that output (`Orchestrator.ApplyNewInputs`, which a form that
saves a value can call too). When one differs, for example after a person renewed the
licence of Connect and started the core again, the core opens the work item of the kind
`pack-inputs`, "Apply the new inputs of <title>", for `40-platform` and `50-app` and the packs
whose inputs changed:

- It plans and waits for approvals like any other work item; the policy gives its tier.
- Its plan of `40-platform` may change only the Secret `<name>-inputs` of its packs, and its
  plan of `50-app` only the modules of its packs. A plan that changes another address, such
  as drift of the gateway, fails.
- After the apply of `40-platform` and before the apply of `50-app`, the core runs the
  incident runbook of each of its packs (`incident.runbook` with `incident.component`, such
  as `restart-component` on `server`), because an application reads its inputs when it
  starts. A runbook without a standing approval waits for a decision, and the work item goes
  on before the restart.
- The apply of `50-app` changes nothing when the packs are installed. After a first install
  that failed for want of a valid value, such as the first administrator of Connect, which
  fails closed on 402, it installs what is missing with the new value.
- The verification checks the packs of the work item. When `50-app` was never applied, it
  has no application to check.
- A failed work item of new inputs runs again for the same packs (Run again).

It opens no work item when the layer has no such output yet (a layer that was never
applied, or one from before the output, which gets it at its next apply), when the
revisions are equal, or when an open work item changes `40-platform`: that apply writes the
new values too, but no restart follows it.

A new release of the core can give an installed pack a new input, as #382 gave JupyterHub
its generated `shared-password`. At the start of that core, the update of the platform code
(`platform-update`) opens first, and its pull request brings the new deploy files of the
pack, which read the value from `<name>-inputs`. When that pull request changes `50-app` and
the revision of an installed pack differs from the output of `40-platform` (or the layer has
no such output yet), the work item plans `40-platform` too, before `50-app`, and its
description says why (`Orchestrator.withNewInputs`). Without it, `50-app` would start the
pack with a Secret that does not exist yet, and the work item of new inputs could not open
beside the update, which changes the same layers. The update runs no incident runbook: the
new values files change the pod template of each component that reads the input, so its
pods start again with the value. The audit event `platform.update_proposed` names the packs
in `new_inputs`.

### D.5 Not built

- A form in the wizard or the dashboard that writes the setting of a pack on Kubernetes.
  "Add an application" (#315) shows the needs of a pack and refuses a pack whose settings
  are missing. A host pack has no setting: its inputs come with "Add" or later with "Give a
  licence" (E.12).
- Encryption on the local target: `secrets.env` is a plain file of the data directory
  with mode 0600, as the other secrets of the core there (`broker.key`,
  `database.password`). The core has no better store on the local target. The message of
  D.3 and "Add an application" say so where a person puts the value.

### D.6 The Posit Connect pack

`packs/connect/PACK.md` has the details: the pinned chart and images, the licence, content
that runs as Kubernetes Jobs in the namespace of the application (the Jobs mount the
claim of the data directory, which is in that namespace), the checks, the upgrade without
a rollback, the start script that stops Connect on SIGTERM so that a licence key is
deactivated, the backup and restore of the database and the data directory together with a
restore drill, and what needs a real licence.

### D.7 Inputs from another owner

**Built for #394.** A security team can keep the inputs of a pack in its own store, such as a
vault that the External Secrets Operator or Sealed Secrets copies into the cluster. The
rules of drift of the environment then delegate the Secret `<name>-inputs` to that tool
(`docs/PLAN.md` section 5.8):

```json
{"delegate": [{"owner": "external-secrets", "secrets": ["connect/connect-inputs"],
  "reason": "The licence comes from the vault of the security team",
  "requested_by": "...", "work_item": "WI-0032"}]}
```

- `40-platform` makes no Secret `<name>-inputs` for the pack, also when the core gives
  inputs. The chart reads the Secret of the other tool by the same name, so the tool must
  write every key that the chart reads, the generated inputs too.
- At its start the core asks for no inputs of the pack and gives the jobs none, and "Add an
  application" does not refuse the pack for want of a setting. The catalog lists "the
  Secret `<name>-inputs`, which `<owner>` supplies" in place of the values that a person
  gives. The sign-in of the pack (`POST .../credentials`) answers 409: the value is where
  the other tool keeps it.
- No drift arises: the state has no such Secret. The drift report lists the Secret as owned
  by the tool, says whether it exists, and names the field manager that wrote its data.
- Make the delegation before the other tool writes the Secret. On an installed pack, the
  plan of the delegation destroys the Secret that the platform made, and the approval page
  shows it. Sealed Secrets and the External Secrets Operator do not take over a Secret that
  another owner made, so the other tool writes its own Secret after the apply. A pod that
  starts in between waits for the Secret.
- Only the Secret of the inputs of a pack on Kubernetes can come from another owner. A host
  pack keeps its inputs in the parameters of its machine. The other Secrets of the platform
  hold values that the platform needs itself, such as the password of the database role.
- Not built: the start check of the packs of `--pack` runs before the core reads the rules,
  so it still asks for their inputs.

## Part E — The host runtime on AWS, with Posit Connect on a VM

**Decided 2026-12-03 by the owner (#328):** the design of this part, with the choices of
section E.15. **Changed 2026-12-03 by the owner (#383):** Connect needs a licence. To
evaluate it, a person requests Posit's free 30-day trial licence and gives it like any
other licence, at the install or later (E.12). Steps 1 to 5 of E.16 are built and ran: the
rights, the manifest, the machine, the step `install` with the pack `packs/connect-vm`,
and the first live run. Of step 7 the step `licence` is built, and of step 8 the values
for a host, the work item of a new licence and the state "Needs a licence".

The owner asked for Posit Connect on a virtual machine of its own. In a container Connect
needs a licence: on kind it logged "We were unable to start a trial on this machine" (#324).
The first live run showed the same on a VM: the licence service gave the machine no trial
(#383). Part E builds the runtime `systemd` of Part B for hosts that a layer makes on AWS,
with Connect as the first pack. Open OnDemand comes later on the same runtime (E.14).

Not in Part E: servers that exist in a data centre (B.12 stays as it is), Azure and Google
Cloud, two packs on one host, and Windows.

### E.1 What Posit says, and what it limits

The sources are Posit's documents and package repositories on 2026-12-02: the requirements
and the installation of Connect 2026.11.1, the licence management page, the configuration
reference, the API reference, the upgrade page, the end user licence agreement (EULA), and
the build files of Posit's own Connect images.

| Subject | What Posit says | What it means for the design |
|---|---|---|
| Operating systems | RHEL 8, 9, 10; SLES 15 SP6, SP7; Ubuntu 22.04, 24.04, 26.04; Debian 13 | Ubuntu 24.04 LTS. Posit's own Connect image uses it, and AWS lists the SSM agent in Canonical's image of 24.04 |
| CPU architecture | x86-64 on every distribution. ARM64 for Ubuntu 24.04, Ubuntu 26.04 and RHEL 10 | Graviton is possible on Ubuntu 24.04 |
| Size | "a minimum of 16 GB of RAM and 100+ GB of disk storage". "Install Posit Connect on its own dedicated server" | No type under 16 GiB. One machine for each pack |
| Packages | The apt repository `https://dl.posit.co/public/pro`. Its `InRelease` file has a good signature of Posit's key `51C0B5BB19F92D60`, and its `Packages` index has the SHA-256 of each package | The release record pins the URL and the SHA-256 of each package. The install checks the SHA-256 |
| R, Quarto | Posit's open apt repository `https://dl.posit.co/public/open`, signed with the same key, has `r-4.6.2` and `quarto` 1.11.9 for amd64 and arm64. Posit's image of Connect 2026.11.1 has these versions | Pinned the same way |
| Python | Posit no longer builds Python and points to `uv python install`. Posit's image of 2026.11.1 has Python 3.14.10 | `uv` pinned by URL and SHA-256 |
| Evaluation | Workbench 2026.11 and Posit's own Connect image need a licence key or a licence file. A person requests a free 30-day trial licence at `https://posit.co/trial-license/`. The first live run (#383): at the install of the package the licence manager logged "Error beginning a trial: (38): In the LimeLM account either the trial days is set to 0, OR the account is set to not auto-upgrade and thus no more verified trials", and `license-manager status` showed `Trial-Type: Verified`, `Status: Expired`, `Has-Trial: No` | No automatic evaluation. A trial licence is a licence like any other (E.12) |
| The package installer | Posit's image installs the package with `RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1` (`connect/2026.11/scripts/install_connect.sh` of `posit-dev/images-connect`). Read in the `postinst` of the arm64 package 2026.11.1 on 2026-12-03: with the variable set to any value it skips `license-manager initialize` and does not start `rstudio-connect.service`; it always enables the unit. The package holds `/opt/rstudio-connect/bin/license-manager` | The install of a host pack sets it from `deploy.host.install_environment`, whose names and values the core allows from a fixed list (the owner's decision on #383). The step starts the units itself. The steps find the licence manager as `bin/license-manager` of a package of the record (`dpkg -L`) |
| Trial terms (EULA section 2) | Use the trial only "to review, demonstrate, and evaluate", and not "for any purpose other than the sole purpose of determining whether to purchase a license". Do not "install or use more than one copy of the Trial Version or use the Trial Version on more than one computer". Do not "alter the contents of a hard drive or computer system to enable the use of the Trial Version for an aggregate period in excess of the trial period". "Regardless of any such metering, you must stop use at the end of the free trial period" | The terms cover a trial licence too: rules 1 and 2 of E.12 |
| Licence | A licence file is preferred: it needs no network. A `.lic` file in `/var/lib/rstudio-connect` takes precedence over the other licence methods. A key needs the network to activate and to deactivate (Posit names `www.wyday.com:443`). Deactivate a licence before you move it to another system. The startup script of Posit's older image deactivates a key when the container exits, and finds the state of the activation in a directory below `/var/lib` on the root disk | The step `licence` writes the file into the data directory or activates the key on the machine that runs. On a VM the activation stays on the machine across restarts and upgrades. The design deactivates only when the pack is removed |
| First user | "Connect always allows creation of the first account, which becomes the initial administrator account." The API reference: "For password authentication, you can use this endpoint without an API key to create the first user" (`POST /__api__/v1/users`). The bootstrap of programmatic provisioning "will fail if Connect is configured with password authentication without email sending" | The install makes the first administrator through `POST /__api__/v1/users` on the loopback address, before a route or a firewall rule exists (E.6) |
| Upgrade | `apt-mark unhold`, install, `apt-mark hold`. "We recommend creating a backup of the Posit Connect database and data directory before upgrading." "If you need to roll back to a prior version, you will need these backups." The service restarts; the downtime is under 10 minutes | Each release record has `schema_change: true`, as in `packs/connect` |
| Data directory | `Server.DataDir` must be on a file system mounted with `exec`, with `apps` and `trash` on one file system | One data volume holds the whole data directory |
| Health | `/__ping__` answers 200 also with an expired licence; every other page answers 402 (#324, #383). The public settings endpoint has no version | The checks of `packs/connect`. At first the version comes from the layer (E.9). The step `licence` fails when the primary check answers 402 after it |
| Metrics | Connect sends OpenTelemetry metrics to an OTLP HTTP endpoint. For a trial licence, `license.expiration.days_remaining` gives the days of the trial that remain | The collector on the host reads it (E.9, stage 2) |

### E.2 The model

- The manifest gets `deploy.kind` `host`. A component of such a pack has the runtime
  `systemd` and a `unit` (B.4). The core brings the layer code, and the pack brings data,
  as for `helm`. For hosts that AWS makes, this replaces the plan of B.10 and B.12 that the
  pack brings its own layer (`deploy.kind` `layer`). That plan stays for hosts in a site.
- A host pack has one machine. The pack does not choose its network, its image or its
  identity: the layer does.
- Debug sessions and runbooks reach the host through AWS Systems Manager Run Command, with
  documents of the core (E.10). For hosts on AWS this takes the alternative of the open row
  "Access to a host" of B.13. The SSH certificate of B.7 stays the plan for hosts in a site.
- With this, steps 4 (the site runner) and 5 (the certificate and the helper) of B.14 are
  not needed for hosts on AWS: the runners run in the VPC already, and Systems Manager is
  the access.

The fields of `deploy` for the kind `host`:

| Field | Content |
|---|---|
| `host.os` | `ubuntu-24.04`, the only value at first |
| `host.port` | The port that the application listens on, for the route and the firewall rule |
| `host.data` | The absolute path that the data volume holds, and its default size in GiB |
| `host.instance_type` | The default type, from a list that the core keeps (E.13) |
| `host.files` | Configuration files of the pack: a source below `host/` of the pack, a path on the host, a mode. A file has placeholders of a fixed list (E.6) |
| `host.hooks` | Optional scripts of the pack below `host/`, run as root at fixed points. One point at first: `after_start`. Decided by the owner (E.15) |
| `host.install_environment` | Optional variables of the environment of the install of the packages, each a name and a value of a fixed list of the core. The list has `RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1`. Decided by the owner (#383) |
| `inputs` | As in Part D |
| `route` | `port`, `hostname`, `timeout_seconds`. No `service`: the core makes the Service |
| `timeout_seconds` | The time limit of one step on the host, 60 to 3600 seconds |

The core writes the type and the size of the data volume into the map `hosts` of
`40-platform`, as it writes `packs` (C.2). A person changes them there, with a work item.

A release record of a host pack has `packages` and `runtimes`, each with the architecture,
an `https://` URL and the SHA-256, and `schema_change`. For Connect 2026.11.1:

| Package | arm64 SHA-256 | amd64 SHA-256 |
|---|---|---|
| `rstudio-connect` 2026.11.1 | `712e07c1ff3ab7049fd8f32b931112145aca25d45bbdad225dcfc9933061c61c` | `21eae79fac3c64ade38ff0826dceeea249a6e1d70005d9aefc46401afff74438` |
| `r-4.6.2` | `81debc63f924e4456955ca7e1df5199de598b8e5b2f783d1217792607f3fcdb4` | `9cd22ded77ab8097a939ef4d8205f23404657879b30ef6ab8ceaedbb761bc4d7` |
| `quarto` 1.11.9 | `17aef0c6b02c93a295483063571b5db3315095fe76f4274f286f1f9e44cdac9e` | `64078d1623d9ab89da766591f3410a0756f3737a37efb0897c7e84b863bf092a` |

The URLs are below `https://dl.posit.co/public/pro/deb/ubuntu/pool/noble/main/` and
`https://dl.posit.co/public/open/deb/ubuntu/pool/`, as the `Filename` fields of the signed
indexes give them. The arm64 package of Connect has 486 MB, the amd64 package 581 MB. A
runtime installs next to the others and is never removed: content can need an older R.

### E.3 The layer of the machine

The choice: where the instance, its volumes, its firewall and its identity are.

| | 1. A host module in `40-platform` for each host pack (chosen) | 2. Everything in `50-app` | 3. A new layer `45-hosts` |
|---|---|---|---|
| What is where | `40-platform`: the machine, the data volume, the security group, the instance role, the fixed documents, the database password. `50-app`: the steps on the host, the snapshot before an upgrade, the route | Both parts in the module `app_<name>` | `45-hosts`: the machine and the fixed documents. `50-app` as in 1 |
| New rights of `applier-40-platform` | Instances, volumes, security groups, an instance role and profile below `/clanker-workload/<env>/`, documents, parameters below `/clanker-host/<env>/`. Today it reads one secret and describes load balancers | None | None |
| New rights of `applier-50-app` | An AWS provider: today it has none, and `platform/stacks/aws/README.md` says so. Its deploy documents (`clanker-<env>-deploy-*` only), commands with the documents of the environment, snapshots of the data volume, one rule of the security group | All of 1 | As in 1 |
| What an upgrade can touch | The software on the host. It cannot make or end an instance or change a role | Instances and roles: each `50-app` grant has these rights, also an upgrade of Paperboat | As in 1 |
| Work in the core | The targets of an addition (C.2) get `module.host["<name>"]` | Little | The list of layers is fixed in the code (`internal/orchestrator/types.go`): the orchestrator, the drift check, the state key, a new applier role, and a stub of the layer on the three other targets |

Every option needs new rights in `00-bootstrap`. Only the installer applies that layer, so
the owner runs the installer on the live environment before the core can add the pack. A
change of a machine (its type, its disk) plans `40-platform` with the target of that host.
A new version plans only `module.app_<name>` of `50-app`, as in C.2.

### E.4 The machine

| Part | Choice |
|---|---|
| Image | Ubuntu 24.04 LTS of Canonical, from Canonical's public parameter in Parameter Store: the `ebs-gp3` image for the architecture of the type. A filter by the owner of the image needs an AWS account ID in the code. The machine ignores later images (`ignore_changes` on `ami`), so a new image never replaces it. Security updates come from apt (the unattended upgrades of Ubuntu); the package of the application is on hold |
| Type | A setting, with the default of the pack. Chosen: `r7g.large` (Graviton, 2 vCPU, 16 GiB). E.13 has the others |
| Subnet | The first private subnet of `10-network`, so that a later change of the list does not move the host. The volumes and the instance are in its zone. No public address |
| Volumes | A root volume of 30 GiB and a data volume of `data_gb` (default 100 GiB), both gp3 and encrypted with the default key of EBS. The data volume is a resource of its own: it survives a replacement of the instance, and its deletion makes a final snapshot |
| Tags | The default tags of the layer, with the required tags of the organization, in the create request of the instance and of each volume. The AWS provider sends the default tags for the instance and for its root volume in the `RunInstances` request itself (provider v6.73.0, `ec2_instance.go`), so no launch template is needed |
| Metadata | IMDSv2 only, with a hop limit of 1. A firewall rule on the host lets only root reach the metadata address, so content that Connect runs cannot take the credentials of the instance |
| Security group | A group of its own. Inbound only the port of the pack, from the security group of the cluster nodes, where Envoy runs, and only after the first administrator exists (E.6). No SSH and no key pair. Outbound open. The network of the account can limit it; TCP 80 and 443 are enough for Posit, Ubuntu, Systems Manager and the licence service |
| Database | `30-data` makes a security group for the hosts and a rule on the group of PostgreSQL that admits its members on the port of PostgreSQL. The instance is a member, and `30-data` has an output with the ID of that group. The rule is in `30-data` because the plan guard of the core refuses a plan of `40-platform` that adds a rule to a group of another layer (rule `foreign-attachment` of `runbooks/policy/guard.rego`) |
| Access | The SSM agent of the image. Its calls go out over HTTPS through the NAT of the network. No layer makes VPC endpoints, and the scope forbids them |
| Identity | A role and an instance profile below `/clanker-workload/<env>/`, with the permission boundary, and a policy of its own (E.11). Not the AWS managed policy for Systems Manager: that one can read every parameter of the account |
| Recovery | The automatic recovery of EC2 stays on: it keeps the instance, its ID, its address and its volumes. Nothing replaces the instance by itself. E.12 has the rule for a replacement |

### E.5 The steps on the host

The layer runs each step with `clanker host run` in a `local-exec` provisioner, as
`modules/aws/service-address` runs its wait. The command sends a document of the
environment with Run Command, waits for the result, prints the output, and fails the apply
when the step fails. A step has no secret in its parameters: the command history of the
account shows them to each reader.

| Document | Made by | Sent by | What it does |
|---|---|---|---|
| `clanker-<env>-deploy-<name>` | `50-app`, from the template of the core with the files of the pack and the record of the version | `applier-50-app` | The steps `prepare`, `install`, `licence` and `restore` |
| `clanker-<env>-kit-<name>-read` | `40-platform`, fixed | `debugger`, `runbook` | The reads of a debug session (E.10) |
| `clanker-<env>-kit-<name>-unit` | `40-platform`, fixed | `runbook`, `applier-50-app` | Start, stop or restart a unit of the pack, from a list of allowed values |
| `clanker-<env>-kit-<name>-backup` | `40-platform`, fixed | `runbook` | Stop the units and dump the database to the data volume, or start the units |
| `clanker-<env>-kit-<name>-drill` | `40-platform`, fixed | `runbook` | Mount a volume from a snapshot read-only, and check the dump and the files |

The parameters of the fixed documents have `allowedValues` or `allowedPattern`, which Run
Command checks before it runs anything. The two prefixes keep the fixed documents, which the
debugger and the runbooks run as root, out of the reach of `applier-50-app`: it can write
only `clanker-<env>-deploy-*`.

Why Run Command and not cloud-init: user data runs once, at the first boot. A change of it
replaces the machine or does nothing, and its output and its result do not reach the apply.
A step of Run Command runs at each apply that needs it, and its failure fails the apply.

**Built in step 4:** the plan of the addition of a pack is made before `40-platform` makes
the machine, so the plan of `50-app` cannot hold the ID of the instance or of the data
volume. `clanker host run --env <env> --pack <name>` finds them when it runs, by their Name
tags `clanker-<env>-<name>-host` and `clanker-<env>-<name>-data` with the tag `clanker_env`,
and gives the ID of the volume to the document as the parameter `volume`. Each value that
a later step needs from the machine, such as the private address for the EndpointSlice of
the route (E.8), has the same limit: it is read when the step runs, or the addition plans
`50-app` after the apply of `40-platform`.

### E.6 Install and configuration

The first apply of `50-app` for the pack:

1. **`install`.** Mount the data volume at `host.data`, found by its volume ID below
   `/dev/disk/by-id`; make a file system only when the volume has none. Download each
   package and runtime of the record, check its SHA-256, install it with apt (apt takes the
   dependencies from the signed archive of Ubuntu), and hold the package. Install `uv` and
   Python. Install the PostgreSQL client of the major version of the server, from the
   signed apt repository of PostgreSQL. Write the files of the pack. Write the environment
   file of the unit (mode 0600, owner root) with the database password, which the instance
   reads from its parameter. Start the units, and wait until `/__ping__` answers on the
   loopback address and the installed version is the version of the record. Then it
   prints the status of the licence manager of the application, when a package of the
   record has `bin/license-manager`.
2. **The hook `after_start`** of the pack runs after each start of a step, with
   `FIRST_START=1` the first time. In the step `licence` it gets each generated input in
   `CLANKER_INPUT_<KEY>`. When Connect has a valid licence and no user, the hook of Connect
   sends `POST /__api__/v1/users` to the loopback address with the user name `admin` and
   the password that the core made (`admin-password`). Without a valid licence Connect
   answers 402, so the first administrator waits for the step `licence`. The core shows the
   password with "Show the sign-in", as #347 does for `packs/connect`. When the hook fails,
   the apply fails and nothing below runs.
3. **The ingress rule** of the security group from the cluster nodes, and the route (E.8).
   Until step 2 has passed, the port of the host takes no connection from outside the host,
   so nobody else can make the first account.

**Built in step 4:** the step `install` without `uv`, Python and the PostgreSQL client. It
writes the configuration files, the environment file and a drop-in of each unit before it
installs the packages, because the package of Connect starts its unit when it is
installed. The drop-in makes the unit need the mount of the data volume and the guard of
the metadata address. The manifest names the variable of the password
(`deploy.host.database_password_variable`); for Connect it is `CONNECT_POSTGRES_PASSWORD`.
The step waits for the first check of the manifest on the loopback address, and accepts a
Debian revision of the release (`2026.11.1-1` for `2026.11.1`). It installs each package
with the variables of `deploy.host.install_environment`, which reach the scripts of the
package through apt and dpkg. A package that the step installed before from the same
SHA-256 stays, so the variable acts only on a new install of a package.

The configuration file `rstudio-connect.gcfg` comes from the pack with placeholders of a
fixed list: `@@SERVER_ADDRESS@@` (the URL output), `@@DATABASE_HOST@@`, `@@DATABASE_PORT@@`,
`@@DATABASE_NAME@@`, `@@DATABASE_USER@@`, `@@DATABASE_SSLMODE@@`, `@@DATA_PATH@@`, and the
paths of the runtimes. The layer replaces them with `replace()`. It does not use
`templatefile()`: a template can call functions of OpenTofu, such as `file()`, on the
runner. The password is not in the file: Connect reads `CONNECT_POSTGRES_PASSWORD` from the
environment of the unit, as the Kubernetes pack does. The file of Connect sets the
PostgreSQL URL, `Server.Address`, the paths of R, Python and Quarto, the package repository
of Posit, the service log to the journal, and the access log to a file.

The database is the database and the role of the pack that `40-platform` makes already
(#180, C.2). The host module writes the password of that role to the SecureString
parameter `/clanker-host/<env>/<name>/database-password`, with the default key of Systems
Manager. The password is in the state of `40-platform` already, as for the Secret
`<name>-db`.

The values that a person gives (Part D) and the password of the first administrator do not
go through OpenTofu on a host, and not into the cluster: the core gives a host pack no
`pack_inputs` and no `pack_inputs_revision` of `40-platform`. The core writes them as
SecureString parameters below `/clanker-host/<env>/<name>/inputs/<key>`, encrypted with its
own KMS key, whose policy lets the instance role decrypt them through Systems Manager. The
planner refreshes the parameters that a layer manages, so a parameter of a layer would give
it these values; with this it never reads them. `50-app` gets only their revision in
`host_inputs_revision`, which starts the step `licence` when it changes (E.12).

### E.7 Upgrade and rollback

An upgrade stays on the same machine. A new machine is never the way to a new version
(E.12). The change of the version line plans `module.app_<name>`, and the apply runs:

1. `prepare`: stop the units, and dump the database of the pack with `pg_dump` to
   `backups/` on the data volume. The name of the dump has the version that ran and the
   time.
2. `snapshot` (`clanker host snapshot`): a snapshot of the data volume, with the tags of the
   environment and of the pack, the version that ran, the time, and the name of the dump.
   Connect is stopped, so the snapshot holds the data directory and the dump of the same
   moment.
3. `install` of the new packages and runtimes, then the start, the hook, the wait and the
   check of the version, as in E.6.

The snapshots are not resources of the state, so no plan replaces or deletes one. A second
attempt after a failed upgrade makes a new snapshot and keeps the first one. The step
`snapshot` deletes the snapshots of the pack that are older than 30 days, and always keeps
the newest three. The dumps on the volume follow the same rule.

The downtime is the time of these steps. Connect migrates its database when it starts, and
Posit does not support a downgrade, so each record has `schema_change: true`: a failed
upgrade goes to a person, and no automatic rollback runs (S9).

A restore is a work item that a person starts (T3): "Restore <title> from the snapshot of
<time>". It is not a runbook, because it replaces the data volume. It plans `40-platform`
with the snapshot as the source of a new data volume. The plan shows the replacement of the
volume, and the old volume makes its final snapshot. Then it plans `50-app` with the version
of the snapshot. The step `restore` reads the dump that the tags of the snapshot name into
the database of the pack with `pg_restore --clean`, installs the old package with an
explicit version, and starts the units.

### E.8 Routing

| Option | How | For | Against |
|---|---|---|---|
| 1. A Service and an EndpointSlice (chosen) | The chart `<name>-platform` of `50-app` makes a Service with no selector, and an EndpointSlice with the private address of the host and `host.port`, in the namespace of the pack. The HTTPRoute of the pack points at that Service | Standard Gateway API. The route, the host name and the HTTPRoute stay as for every pack (C.3, C.4). Envoy Gateway finds the endpoints of a Service through its EndpointSlices, and its documents name a Service and an EndpointSlice as the way to a backend outside the cluster | The layer writes the address, which changes only when the instance is replaced. The applier of `50-app` writes EndpointSlices: on AWS it is a cluster administrator. The role `admin` may have no right on them (E.17) |
| 2. A `Backend` of Envoy Gateway | An object of Envoy Gateway with the address | One object | Off by default in v1.10.0. Its documents warn that a `Backend` can reach Envoy itself, with its admin endpoint. A change of the whole gateway |
| 3. A target of the load balancer | A target group on the NLB of Envoy | No hop through Envoy | The service controller of EKS owns that NLB, and the scope refuses each create of Elastic Load Balancing |
| 4. The address of the host | People open the private address and the port of the host | No gateway | No host name, a firewall rule for the whole VPC, and a second path for the checks of the core |

- The address is `http://<name>.<app_domain>:<public_port>`, as for every pack after the
  first (C.3). AWS has no `app_domain` yet; step 4 of C.11 makes it (#330). **Decided
  2026-12-03 by the owner:** one wildcard record `*.src-<env>.<zone>` is an alias of the
  internal NLB of the gateway, so `app_domain` is `src-<env>.<zone>` and a pack is at
  `<name>.src-<env>.<zone>`. The zone is the public zone that the installer uses for the
  names of the core; it comes from the setting of the installer, never from the
  repository. Until the record exists, a host pack can have no route on AWS.
- TLS is as for the other packs: plain HTTP on the internal load balancer (C.3). The network
  path into the VPC is the protection.
- The dashboard shows the URL output of the pack (C.3).

### E.9 Health and verification

In two stages:

1. **The checks of the core**, through the gateway, as for `packs/connect`: `ping`
   (`/__ping__`) and `settings` (`/__api__/v1/server_settings/public`, primary). The version
   source is `layer`: the step `install` checks the installed version and `/__ping__` before
   the apply ends, so after an apply the output of the layer is the version that runs. The
   approval page says that no running version is read (B.5). On a host pack without a
   valid licence the primary check answers 402: that is the state "Needs a licence" of
   E.12, a finding for a person, not an incident with a restart and not a rollback.
2. **The collector on the host** (B.3, B.7), which the host module installs from a pinned
   package of the collector project: the receiver `systemd` for the state of the units,
   `hostmetrics` for the charts of B.16, and an OTLP receiver on the loopback address for
   the metrics of Connect, of which it keeps `license.expiration.days_remaining`. It sends
   to the endpoint of the core with the token of the environment. The core then warns 14, 7
   and 1 days before the end of an evaluation or a licence, and the version can come from a
   version file that the step `install` writes (the source `file`). The core reduces only
   Kubernetes data today (`internal/observation`), so this stage needs work in the core.

**Built in step 4:** until the route exists, the URL output of a host pack is empty. The
check after an apply then passes on the version output, which the step `install` wrote only
after it checked the first check on the loopback address and the installed version, and the
monitor takes no sample of the pack. A change of the whole environment does not fail on a
host pack without a route.

The logs are read in a debug session (E.10). The collector sends no log line (B.7).

### E.10 Debug sessions and runbooks

**Debug.** For a component of the runtime `systemd`, the runner sends the document `read`
with the session of the debugger, and fetches the output with `GetCommandInvocation`:

| Read | On the host |
|---|---|
| `logs` | The last `lines` lines of the journal of the unit |
| `events` | Named properties of the unit (the active state, the sub state, the number of restarts, the start time) and the start and stop lines of systemd for it. Not all properties: they hold the environment, which holds the database password |

The document has the commands. Its parameters are the read, the unit (one of the units of
the pack) and the number of lines. The output is scrubbed and cut as today; Run Command
also cuts long output (E.17). The grant is the grant of today: 15 minutes, recorded. The
debugger cannot start a Session Manager session: the scope refuses `ssm:StartSession`, so
no agent role has a shell on a host. A pack adds no read and no command (rule 2 of section
5.7 of `docs/PLAN.md`); the status of the licence is in the output of the steps (E.6).

**Runbooks.** A runbook of a host pack gets the session of the runbook identity and
`TARGET_HOSTS`, the instances of each component from the targets. The runner image has no
AWS command line, so a script calls `clanker host`:

| Runbook | Tier | What it runs |
|---|---|---|
| `restart-component` | T1, mitigation | `clanker host unit --component <component> --action restart`, which waits until the unit is active. On a VM a restart keeps the activation of the licence: its state is on the machine |
| `data-backup` | T1 | `clanker host backup`: the document `backup` stops the units and dumps the database, a snapshot of the data volume follows, and then the units start again |
| `restore-drill` | T1 | `clanker host drill`: a volume from the newest snapshot, attached and mounted read-only; `pg_restore --list` of the newest dump and a count of the content bundles; then the volume is deleted |

These are runbooks of the pack; the core has no runbook name in its code (B.9).

**Targets.** The output `targets` of `40-platform` gets, for each component of a host pack,
the instance ID and the private address. The broker reads it, and the approval page of an
addition shows it (B.4).

### E.11 IAM

| Role | New rights | Kept inside the environment by |
|---|---|---|
| Boundary | `ssm`, `ssmmessages` and `ec2messages` in the list of the services that the platform uses | The denies of today on the parameters of the core and on reads by path stay. This ends the rule "no layer reads a parameter, so the boundary allows no `ssm` action" of `platform/stacks/aws/README.md` |
| `applier-40-platform` | EC2 instances, volumes, security groups and their rules; an instance role and profile; documents; parameters; the read of Canonical's public parameter | The names and the tags of the scope, and the third scope policy below |
| `applier-50-app` | An AWS provider. Its deploy document; commands with the documents of its environment and their results; snapshots of the data volume; one ingress rule | The documents `clanker-<env>-*`, the instances with `clanker_env`, the snapshots with the tag in the request |
| `planner` | The reads of a refresh: documents, instances, volumes, snapshots, the database password parameter of a host, and Canonical's public parameter | It reads the admin secret of RDS today, so the password of one role is no new kind of read |
| `debugger` | `ssm:SendCommand` with the documents `read` of its environment; `ssm:GetCommandInvocation` | The tag `clanker_env` of the instance |
| `runbook` | `ssm:SendCommand` with `read`, `unit`, `backup` and `drill`; snapshots; a volume from a snapshot, attached to the host of the pack and deleted. Today the runbook role has no IAM policy at all | As above |
| Instance role | The calls of the SSM agent (those of the AWS managed policy for Systems Manager, without `ssm:GetParameter` on each parameter); `ssm:GetParameter` on `/clanker-host/<env>/<name>/*`; `kms:Decrypt` through Systems Manager | Its policy names its own path. It has the boundary |
| The role of the core | `ssm:PutParameter` and `ssm:DeleteParameter` below `/clanker-host/<env>/*/inputs/`; its KMS key lets the instance roles decrypt those parameters | A change of the home stack, which the installer applies. **Built (#383):** the statements `WriteTheInputsOfTheHosts` and `EncryptTheInputsOfTheHosts` of the role of the core, and in the policy of the key of the settings `CoreWritesTheInputsOfTheHosts` (encrypt, only the parameters of the inputs) and `HostsReadTheirInputs` (decrypt through Systems Manager, only for the roles `clanker-workload/<env>/clanker-<env>-*-host` of the account and only the parameters of the inputs). Until the installer of the release applies them, "Give a licence" fails with the missing right |

From the Service Authorization Reference:

- `ssm:SendCommand` authorizes the document, which is required, and the instance. The
  condition key `ssm:resourceTag/<key>` tests a tag of the instance. `GetCommandInvocation`
  has no resource type.
- `ec2:CreateSnapshot` authorizes the snapshot, with `aws:RequestTag`, and the volume, with
  `aws:ResourceTag`. The statement `Ec2ResourcesOfThisEnvironmentOnly` of the scope tests
  `aws:ResourceTag` on each resource of `ec2:CreateSnapshot`, and a new snapshot has no
  resource tag, so today the scope refuses every snapshot. The change splits the test: the
  volume by its tag, the snapshot by the tag in the request.

The scope gets a third managed policy, `clanker-<env>-scope-hosts`: a managed policy holds
at most 6,144 characters without white space. Rendered for the environment `test-env`, the
three have 4,441, 5,571 and 2,519 characters. Its statements:

- Documents: no create, change, delete or send outside `document/clanker-<env>-*`. Only
  `applier-40-platform` writes `document/clanker-<env>-kit-*`, and `applier-50-app` writes
  only `document/clanker-<env>-deploy-*`.
- `ssm:SendCommand` only to instances with `clanker_env` = `<env>`.
- No `ssm:StartSession`, no `ssm:ResumeSession`, no associations and no automations.
- Parameters: no write and no read outside `parameter/clanker-host/<env>/*`, except the
  read of Canonical's public parameter.
- IAM: instance profiles only below `/clanker-workload/<env>/`, and `iam:PassRole` of a
  workload role only to `ec2.amazonaws.com`.

This changes one more rule of the README: a layer now writes a secret, the database
password, as a SecureString parameter. Secrets Manager stays closed to the agent roles.

Each new call gets its entry in `permissions.yaml`. Each new resource type of a layer
(`aws_instance`, `aws_launch_template`, `aws_ebs_volume`, `aws_volume_attachment`,
`aws_iam_instance_profile`, `aws_ssm_document`, `aws_ssm_parameter`)
fails the test of `internal/permtable` until it has one. The offline check
(`scripts/verify/aws-permissions-check.sh`) then shows that the policies allow each call,
with the two made-up required tags on each create.

### E.12 The licence

**Decided 2026-12-03 by the owner (#383), in place of the two modes of #328:** Connect needs
a licence. To evaluate it, a person requests Posit's free 30-day trial licence at
`https://posit.co/trial-license/` and gives the file or the key like any other licence, at
the install or later. The pack can be added before the licence arrives.

- "Add an application" says that Connect needs a licence, links the trial licence, and
  offers the file or the key, or none for now: `deploy.optional_groups` names the input group
  `license` with the title of the choice without a value, `Give it later`. The core then
  starts without the setting, and the check of D.3 does not stop it.
- The install sets `RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1`, as Posit's image does, so
  the package does not try to start a trial. Connect starts with no licence.
- **A pack without a licence** runs. Connect answers `/__ping__` and 402 on every other
  page. The steps print `license-manager status` (E.6). The Overview shows the pack as
  "Needs a licence" with those lines, the link to the trial licence, and "Give a licence".
  It is not Failed: no incident, no restart runbook, no rollback. The check after an apply
  passes on the install, and says that the pack needs a licence (E.9).
- **A licence given later** is a value of Part D for the pack. "Give a licence" saves the
  file or the key; the core writes the parameter, and the work item "Apply the new inputs of
  <title>" plans `50-app` only, limited to `module.app_<name>.terraform_data.licence`: the
  new revision runs the step `licence` on the machine that runs now, without a new install
  and without a new machine. A new machine would be a second computer under the trial terms.

The step `licence` (`platform/modules/aws/host-app/deploy.sh`):

1. It reads the inputs from their parameters. An input that a person did not give has none.
2. It stops the units. A licence file goes into the data directory as `<name>.lic`, owned
   by root with mode 0600, in one rename. Without a file, a licence key goes to
   `license-manager activate` of the package, and an earlier `<name>.lic` is removed; the
   units are stopped, so no content sees the key on the command line. A key that the
   licence manager refuses starts the units again as they were, and fails the step.
3. It starts the units, waits for the first check, and fails when the primary check answers
   402: the application did not take the licence.
4. It prints the status of the licence manager, with only the name of a line whose name has
   `key` and without a line that holds the key, and runs the hook with the generated
   inputs. No output and no log of the step holds the key, a line of the file or a password.

A key needs outbound HTTPS from the machine to Posit's licence service; Posit names
`www.wyday.com:443`. A file needs no network.

The rules:

1. **No reset.** While a host pack runs on a trial licence, the core refuses a plan that
   replaces or destroys its instance or its root volume, except the removal of the pack.
   The machine ignores a new image and a change of its user data. No runbook reinstalls the
   operating system or deletes the state of the licence manager.
2. **One copy.** The core refuses a second host of the same pack on a trial licence, in any
   environment of the core. A pack that ran on a trial licence and was removed needs a
   licence that is not that trial when it is added again.
3. **The end.** The collector of the host (E.9, stage 2) gives the days that remain. The
   core shows them on the Overview, and opens a finding 14, 7 and 1 days before the end.
   At the end Connect answers 402 again: give a licence, or remove the pack. The core
   proposes no restart, no reinstall and no new machine. Until the collector exists the core
   does not see the end of a trial: the Overview keeps showing the licence that was given,
   with "Give a new licence".
4. **A new licence.** "Give a new licence" on the Overview opens the same work item as the
   first licence: a file replaces the old file; a key, with no file, is activated. On
   Kubernetes the work item of a new value applies `40-platform` (D.4).
5. **Restarts and upgrades** keep the licence: the file is on the data volume, and the
   activation of a key is on the machine. No step deactivates a key when the unit stops.
6. **Removal.** A step at destroy deactivates a key before the instance ends. A licence
   file needs nothing: it goes with the volume.
7. **Hardware.** Not checked: whether a stop and start, a change of the instance type, or an
   automatic recovery keeps the activation of a key. The core does none of these by itself,
   and the approval page of a change of the type says so.

Where the core keeps what a person gave: the values only in the parameters of the host;
in its database the revision of the values (a keyed hash with the signing key of the
broker) and the keys of the inputs, which `50-app` gets in `TF_VAR_host_inputs_revision`.
The output `host_inputs_revision` of `50-app` is the revision that its last apply brought;
the work item of new inputs opens when they differ, at each start, after "Give a licence",
and when a work item on `50-app` ends; a work item of new inputs opens a new one only when
it applied `50-app`, so one whose plan changed nothing does not open itself again. The newest status of the licence
manager comes from the log of each apply of `50-app`. The removal of a host pack removes
its parameters and the record, so that a trial licence never reaches the machine of a later
addition.

Rules 1, 2, 3 (the days), 6 and the approval page of rule 7 are not built yet (E.16).

### E.13 Cost

On-demand list prices of `us-east-1` on 2026-12-02, as in `platform/stacks/aws/README.md`;
168 hours a week; gp3 at 0.08 USD for each GiB and month; snapshots at 0.05 USD for each GiB
and month.

| Type | Architecture | vCPU, GiB | USD each hour | USD each week, machine | USD each week, with 130 GiB of gp3 |
|---|---|---|---|---|---|
| `r7g.large` (chosen) | arm64 | 2, 16 | 0.1071 | 17.99 | 20.39 |
| `t4g.xlarge` | arm64 | 4, 16 | 0.1344 | 22.58 | 24.97 |
| `m7g.xlarge` | arm64 | 4, 16 | 0.1632 | 27.42 | 29.81 |
| `r7i.large` | x86-64 | 2, 16 | 0.1323 | 22.23 | 24.62 |
| `t3.xlarge` | x86-64 | 4, 16 | 0.1664 | 27.96 | 30.35 |
| `m7i.xlarge` | x86-64 | 4, 16 | 0.2016 | 33.87 | 36.26 |

- The snapshots of a data volume that is mostly empty add cents a week. Run Command and
  standard parameters have no charge. There is no new load balancer and no new NAT gateway.
- A `t` type is burstable: in its default unlimited mode, a long load costs more than the
  table says.
- On arm64 the binary R packages of Posit Package Manager were not checked. Without them R
  packages build from source, which is slow on 2 vCPU.

### E.14 Several packs and Open OnDemand

**Several packs (Part C).** Each host pack has its own module `module.host["<name>"]` in
`40-platform` and its own module `app_<name>` in `50-app`. Its names hold the name of the
pack: the instance, the group, the role, the documents and the parameters. An addition
targets `module.platform.module.pack["<name>"]` and `module.host["<name>"]` in
`40-platform`, then `module.app_<name>`; the guard of C.2 allows those addresses. A removal
applies `50-app` first (the deactivation, the route), then `40-platform` (the instance, the
documents, the parameters, the role, and the volume with its final snapshot). The approval
page says that the data goes, and that the final snapshot stays until a person deletes it.
`clanker uninstall` removes the snapshots with the tag of the environment and the
parameters below its path.

**Open OnDemand** fits the runtime: a machine, packages, configuration files, units, a data
volume, a route, and debug reads and runbooks through Systems Manager. It needs more:

- A second source of packages: the apt repository of the project with its key, pinned by
  fingerprint, and exact versions.
- A hook after a change of its configuration (`update_ood_portal`) and a restart of Apache.
- Sign-in through OpenID Connect, for example with the Keycloak pack: a pack that needs
  another pack. Part C has no such dependency.
- A Linux user for each person, and home directories on shared storage: a mount of the EFS
  of `30-data` on the host, with one more rule on the group of EFS.
- A place to run jobs: its Kubernetes adapter against the EKS cluster, which needs an
  identity of the host in the cluster, or a batch system, which is not in this design.

### E.15 Decisions of the owner

**Decided 2026-12-03 by the owner (#328).** Each recommendation of the design is accepted,
with these choices:

| Decision | Choice | The other option |
|---|---|---|
| The licence | Two equal modes, Evaluate and Use a licence, chosen at the install; Evaluate follows the trial terms (E.12). **Changed by #383:** a licence is needed, a trial licence of Posit is given like any other, and the pack can be added before it arrives | One mode only |
| The pack | A second pack `connect-vm` beside `packs/connect`. "Add an application" says which one needs a licence and what Evaluate means | Replace the Kubernetes pack |
| Where the machine is | A host module in `40-platform`, and the steps in `50-app` (E.3, option 1) | Everything in `50-app`, or a new layer `45-hosts` |
| The type | `r7g.large`, arm64: about 20.40 USD a week with its volumes. The owner approved this spend | `r7i.large`, x86-64 |
| Access to a host on AWS | Run Command with documents of the core, and no shell for any agent role (E.10) | The SSH certificate of B.7, also on AWS |
| Scripts of a pack on its host | Hooks of the pack, run as root on its own machine at fixed points, approved with the addition (T3) as a chart is | Only actions of the core |
| Routing | A Service and an EndpointSlice through the gateway (E.8), with `app_domain` = `src-<env>.<zone>` on AWS: one wildcard record `*.src-<env>.<zone>` aliases the NLB of the gateway | The address of the host |
| The first administrator | `POST /__api__/v1/users` on the loopback address, before the firewall rule and the route; the password behind "Copy password" | Sign-in through OpenID Connect |
| Values on a host | The core writes them with its KMS key, and OpenTofu never reads them | `40-platform` with a write-only argument |
| The image | Canonical's public parameter, a new read of the planner | A filter by an AWS account ID |
| The collector on the host | In this build, for the warning before the end of an evaluation and the charts of B.16 | Later |
| Guards that become looser (E.11) | Accepted: the boundary allows `ssm`, `ssmmessages` and `ec2messages`; a layer writes a SecureString parameter; the runbook role gets an IAM policy with writes of EC2 volumes and snapshots; the role of the core writes parameters below `/clanker-host/<env>/` | Keep them, without the parts that need them |
| Names of Connect | The names of Connect's own package (the unit, the service user, the data and install directories, the variable of the installer, the package URLs) can be in the pack `connect-vm` and its documents | — |

### E.16 Build order

Each step is a pull request or a few, merged when CI passes. Only step 5 and the runs after
it change an account, and the runs on AWS are the owner's.

1. **Rights.** The boundary, the third scope policy, the split of `ec2:CreateSnapshot`, the
   layer policies, the instance role, `permissions.yaml`, the permaudit test, the offline
   check, and the tests of `00-bootstrap`.
2. **The manifest.** `deploy.kind` `host`, the runtime `systemd`, the host records, the
   checks of the loader, and `clanker pack validate`. Go tests.
3. **The host module** in `40-platform`, and the output of the security group of `30-data`:
   tofu tests with mocked providers, and a plan of a stand-in with no AWS, as
   `scripts/verify/aws-core-check.sh` does.
4. **The smallest install.** `clanker host run`, and a deploy document with the step
   `install` only. The pack `connect-vm` with its records, its configuration file, and a
   hook that only prints the status of the licence: no first user, no route, no ingress
   rule. Go tests with a fake of Systems Manager, tofu tests, `shellcheck` and `shfmt` of
   the scripts, and a run of the scripts in an Ubuntu 24.04 container against a volume file,
   for the mount and the file system.
5. **The first live slice**, run by the owner. The installer applies `00-bootstrap`,
   `40-platform` makes the machine, and `50-app` runs `install` and the hook, with the port
   closed. The slice has no route, so it does not wait for `app_domain`. **Ran 2026-12-03
   (#383):** the install ended Done, and the evaluation did not start, so the pack needs a
   licence (E.12). The machine stays as the host of the pack: a test machine and then
   another machine would be two computers for the trial terms.
6. **`clanker host`** for the runner: the reads of a debug session on a host, a credential
   without a kubeconfig, the commands for runbooks. Go tests with the fake.
7. **The other steps of `50-app`**: `prepare`, `snapshot`, the first user in the hook,
   `licence`, `restore`, the ingress rule, the Service and the EndpointSlice, the generated
   file of a host pack, and the guard of E.12. Tofu tests and the container run. **Built
   (#383):** `licence`, the first user in the hook, and the install variables, with the
   container run `scripts/verify/host-app-check.sh`.
8. **The core**: the values for a host, the generated password and "Copy password", the
   work item of a new licence, the rules of E.12, and the finding of the 402. **Built
   (#383):** the values for a host, the generated password, the work item of a new licence
   and the state "Needs a licence" with its finding. Not yet: rules 1 and 2 of E.12, and the
   finding of a 402 through the route.
9. **The rest of the pack `connect-vm`**: the runbooks and `PACK.md`.
10. **The collector on the host** (E.9, stage 2).

Steps 7 to 9 wait for step 4 of C.11 (`app_domain` on AWS). Step 5 needs an installer run
with the owner present, so it waits for the go-ahead for the live environment.

### E.17 Not checked

- The format of `license-manager status` of Connect 2026.11 with a valid licence file or key:
  the first live run showed only an expired trial. The steps print the lines as they come,
  and decide on the licence only by the 402 of the primary check.
- That a trial licence file of Posit fits a standard parameter of Systems Manager (4 KB).
- That `license-manager activate` reaches Posit's licence service through the NAT of the
  network, and where the licence manager keeps the state of an activation.
- Whether a stop and start, a change of the type, or an automatic recovery of EC2 keeps the
  activation of a key.
- That Run Command accepts the parameters of each step within its size limits, and how much
  output `GetCommandInvocation` gives before it cuts.
- That the role `admin` of Kubernetes 1.22 and later has no right to write EndpointSlices.
- That `uv` checks the SHA-256 of the Python build that it downloads.
- That Envoy Gateway v1.10.0 routes to the endpoints of a Service with no selector.
- That an anonymous request to Connect can read its version, for the source `http-json`.
- The binary R packages of Posit Package Manager for arm64 on Ubuntu 24.04.
- The packages of Open OnDemand for Ubuntu 24.04 on arm64.
