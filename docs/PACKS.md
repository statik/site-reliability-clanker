# Application packs — design

This document has four parts. Part A says how an application pack works today and what
the core requires from it. Part B is a proposal: a standard way to gather health and
observability data, so that a pack can describe a legacy application that does not run on
Kubernetes, also on servers in a data centre. Section B.13 has what is decided and what is
open. Part C is the design of several packs in one environment. Part D is built: the values
that a person gives when a pack is installed, such as the licence of Posit Connect.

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
- On AWS no layer has a domain today. The plan: the installer gives the layers
  `app_domain`, a name below the public zone that it uses for the core (from the setting of
  the zone, never from the repository), and the ID of the zone. `40-platform` makes one
  record `*.<app_domain>`, a CNAME to the DNS name of the load balancer of Envoy, and the
  applier of `40-platform` gets the right to change records of that one name in that one
  zone. This is a change in the account, so the owner approves it before it runs. The
  addresses stay plain HTTP on the internal load balancer, as today.
- A person finds each address on the Overview of the dashboard: each installed pack shows
  its URL, the output `url_output` of `50-app`, as a link. The API gives it too.

### C.4 Secrets and isolation

Isolated between the packs:

- Each pack has its own namespace. The Secrets `<name>-db`, `<name>-generated` and the
  Secret of the inputs of a person (#316) are there. The pods of a pack run with service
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
  named by its pack and its name in the API, the standing approvals and the audit log. The
  repository still takes no pull request: the core commits the runbooks of a pack when its
  addition merges, and takes them away when its removal merges. The T3 approval of the
  addition covers them.
- Each pack has its own releases repository, `releases.repository`.
- **The update of the platform code (#258)** builds the release tree from the source files
  and the files of every installed pack, in the order of installation, not from the pack of
  the start. When an addition or a removal merges, the core also commits that tree, for the
  release that runs, on `upstream`, and makes that commit a parent of `main` with a commit
  that keeps the files of `main`. So the next release merges the changes of its templates
  into the files of every pack from that commit, without a conflict. A release whose merge
  with `main` changes nothing and has no conflict opens no pull request, so a start after an
  addition opens none.

### C.9 Migration of an environment with one pack

The first start of the new core in an environment that runs one pack:

1. The environment has no row. The pack of the start (the one of `--pack`, or the one in
   `apps/`) becomes the first installed pack, with no host name of its own when its
   manifest asks for none. Paperboat thus keeps `http://localhost:8088` and the address of
   the load balancer.
2. The runbooks of that pack move from `jobs/` to `jobs/<name>/` in a commit of the core,
   and its standing approvals get the name of the pack. Its health samples get its name.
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

- **Wizard.** The first install lists the catalog, and the person chooses one pack or more.
  The first chosen pack that asks for no host name gets the address of the gateway.
- **Dashboard.** "Add an application" lists the packs of the catalog that are not
  installed: the title, the description, the version of the pack, its first release, and
  what it needs: a host name of its own, a namespace for the pods that it starts, a
  database, and the values that a person gives, such as a licence key (#316). An addition
  that cannot work, for example a second pack on a target with no domain, shows the reason
  and cannot start. The Overview shows each installed pack with its health, the version
  that runs and its address, and a button to remove it. The version posture has a row for
  each pack.
- **API.** `GET /api/packs` (the catalog), `GET /api/envs/{env}/packs` (the installed packs
  with the URL, the version and the health of each), `POST /api/envs/{env}/packs` (add,
  approvers and admins) and `DELETE /api/envs/{env}/packs/{name}` (remove, approvers and
  admins). The two last ones return the work item.

### C.11 Build order

1. The model, the catalog, the layout of the forge, the layers `40-platform` and `50-app` for
   several packs on the four targets, and the migration. Checked on kind with two packs.
   Built (#322).
2. The work items of each pack, the verification and the health of each pack, the detector
   and the Investigator. Built so far: the addition and the removal, the scope of a change,
   the check after an apply, the health samples, the observation and the release and
   incident checks of each pack, the debug session in the namespace of the pack of an
   incident, and the pack endpoints of the API. Not built yet: the runbooks of a pack that
   is added after the first start, and the runbooks in `jobs/<name>/` (C.8); until then the
   runbooks repository has the runbooks of the first pack, and a mitigation of an incident
   of another pack is refused before it runs.
3. The dashboard, the wizard and the API documents.
4. Host names on AWS (C.3). It needs the approval of the owner for the DNS record.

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
a form, the kind `text` (one line, pasted) or `file` (a text file), and optionally a group.
Each input needs a value, but one input of a group is enough. The licence of Posit Connect
is a key or a file:

```json
"inputs": [
  {"key": "license-key", "title": "Licence key", "kind": "text", "group": "license"},
  {"key": "license-file", "title": "Licence file", "kind": "file", "group": "license"}
]
```

`clanker pack validate` prints each need and its settings. CI validates every pack with no
secret, so the loader checks only the form of the field, not the values.

### D.2 Where a value is, and where it is not

| Step | Where the value is | Where it is not |
|---|---|---|
| Store | The setting `CLANKER_PACK_<NAME>_<KEY>`: `secrets.env` of the data directory on the local target, not encrypted (the wizard writes it with mode 0600); a SecureString parameter with the KMS key of the core on AWS. A file is in base64 | The repository, the forge |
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
the data directory; on AWS make it a SecureString parameter below the parameter path of
the control plane
```

In the layer, a revision without inputs stops the plan.

### D.4 Not built

- A form in the wizard or the dashboard that writes the setting. "Add an application"
  (#315) shows the needs of a pack and refuses a pack whose settings are missing.
- A new value after the install reaches the Secret only at the next apply of
  `40-platform`, and nothing plans that layer by itself. The application reads the value
  when it starts again.
- Encryption on the local target: `secrets.env` is a plain file of the data directory, as
  for the other secrets of the core there.

### D.5 The Posit Connect pack

`packs/connect/PACK.md` has the details: the pinned chart and images, the licence, content
that runs as Kubernetes Jobs in the namespace of the application (the Jobs mount the
claim of the data directory, which is in that namespace), the checks, the upgrade without
a rollback, the start script that stops Connect on SIGTERM so that a licence key is
deactivated, the backup and restore of the database and the data directory together with a
restore drill, and what needs a real licence.
