# Runbooks

This directory is the content of the `runbooks` repository in the forge.

| Path | Content |
|---|---|
| `jobs/<pack>/` | The runbooks of one application pack, one for each pair of files: `<name>.json` is the definition and `<name>.sh` is the script. This directory is empty here: the runbooks come from the packs (`apps/paperboat/runbooks/` for the example application). The control plane puts the runbooks of each pack of the first start in `jobs/<pack>/` when it seeds the repository, and those of a pack that it adds later when the addition merges (`docs/PACKS.md` C.8). A new release brings the runbooks of each installed pack at its version in a pull request ("The update of this repository" below) |
| `policy/` | The rules that give a plan its risk tier (Rego) |
| `policy/approvals.json` | The number of approvers that a tier T3 change needs, and the tiers that a person may approve through the MCP server |
| `policy/maintenance-windows.json` | The weekly windows in which a tier T3 change can apply. The file is optional and this directory does not have it |
| `notifications/routes.json` | Who is told about which event |

## The approval settings

`policy/approvals.json` has the key `t3_approvers` and the optional key
`mcp_approve_tiers`:

```json
{"t3_approvers": 2, "mcp_approve_tiers": ["T1", "T2", "T3"]}
```

`t3_approvers` is the number of different approvers that a tier T3 change needs. The
allowed values are 1 and 2. A repository without the file needs two approvers. The control
plane reads the file at the head of `main` each time that it needs the number.

`mcp_approve_tiers` lists the tiers that a person may approve through the MCP server
(`docs/MCP.md`). The names are `T0` to `T3`, each one time, in any order. A file without
the key, as each file from before the key, allows `T1`, `T2` and `T3`. An empty list, `[]`,
means that no approval comes through MCP. An approval through MCP counts as the approval
of the person of the token, under the same rules as an approval in the dashboard. It is
refused for a work item that the same person asked for through MCP, at every tier, whatever
the list says.

A file that is not valid is an error. This includes text that is not JSON, a key that is
not `t3_approvers` or `mcp_approve_tiers`, a key that comes twice, a missing
`t3_approvers`, a value of `t3_approvers` that is not 1 or 2, a value of
`mcp_approve_tiers` that is not a list of strings, a name in the list that is not a tier,
a tier twice in the list, and data after the object. While the file is not valid, no work
item is approved, no approval comes through MCP and the broker issues no apply grant.

Tier T2 always needs one approver. No other tier has a number of approvers.

The value of `t3_approvers` also says whether one person approves alone. A run of a runbook
that no standing approval covers needs the approvers of its tier and at least one. With
`2`, the person who asked for the run does not count, so another approver decides. With
`1`, the person who asked may approve the run.

The tier rules (`policy/tier.rego`) give a change of this file a tier, with the input kind
`approval-settings` and the content of the file before and after the change. A change that
lets a person approve tier T2 or T3 through MCP is tier T3, with the rule
`mcp-approvals-widen`: the approvers of tier T3 decide on it. The removal of the key widens
the list to its default. A change that lowers `t3_approvers` is tier T3 too, with the rule
`t3-approvers-lowered` (owner, 2026-12-04); a file without the key, or no file, counts as 2.
Each other change of the file is tier T2, with the rule `approval-settings`, also a change
that raises `t3_approvers`.

The control plane copies this directory into the forge at the first start, and a new
release brings its changes in a pull request ("The update of this repository" below). The
setting `CLANKER_T3_APPROVERS` of a start (1 or 2) replaces this file: the forge gets
`{"t3_approvers": N}` with the number of the setting, and the default list of
`mcp_approve_tiers`. The wizard and `clanker install --cloud aws --t3-approvers N` give the
setting, with 1 as their default. On AWS it is a parameter in Parameter Store. Without the
setting, as with `make demo`, the forge gets the file of this directory, which says 2. A
setting that is not 1 or 2 stops each start.

After the first start the file in the forge rules, and the control plane logs a warning
when the setting and the file differ. A new value of the setting reaches the forge only
through the update of this repository: the release tree has the file of the setting, so the
pull request of the next start proposes it, and a person approves it. To change the file
otherwise, a person proposes a change with git (`docs/GIT.md`, "Change a policy").

## A change of this repository

A person proposes a change of this repository with a push of a branch `propose/<name>`
(`docs/GIT.md`). The pull request is a work item of kind `runbooks-change` without layers.
The control plane checks the files of the branch, merged with `main`, as it reads them:

- The Rego files of `policy/` compile together in strict mode, as `opa check --strict`
  does, tests too. A rule cannot call `http.send`, `net.lookup_ip_addr` or `opa.runtime`:
  a rule decides from its input. The rules `data.clanker.tier.decision`,
  `data.clanker.tier.create_only` and `data.clanker.guard.refusals` must exist.
- `policy/approvals.json` and `policy/maintenance-windows.json`, when they exist, are valid
  as the sections above say. The parser of the control plane is their schema.
- `notifications/routes.json` exists and is valid.
- `jobs/` has one directory for each pack, and each holds a definition `<name>.json` and a
  script `<name>.sh` for each runbook, and nothing else. Each definition is valid.

A change that does not pass waits in ChangesRequested with the problems.

The tier rules at `main` give the change its tier, never the rules of the change.
`policy/repository.rego` has the rules for the input kind `runbooks-change`, with the
changed paths (`paths`) and the runbooks that have a standing approval (`standing`):

| Change | Tier | Rule |
|---|---|---|
| A Rego file of `policy/` that is not a test | T3 | `policy-rules` |
| A runbook that has a standing approval, its definition or its script | T3 | `standing-runbook` |
| `policy/approvals.json`, so that a person may approve tier T2 or T3 through MCP | T3 | `mcp-approvals-widen` |
| `policy/approvals.json`, with fewer approvers of tier T3 | T3 | `t3-approvers-lowered` |
| Each other change | T2 | `runbooks-change` |

For a change of `policy/approvals.json` the control plane also evaluates the rules of
`policy/tier.rego` for the input kind `approval-settings`, with the file before and after the
change (`approvals.before` and `approvals.after`; `{}` for no file). A missing key counts as
its default: two approvers of tier T3, and `T1`, `T2` and `T3` through MCP. The higher tier
wins. No rule makes a change of this repository less than T2. When the rules at `main` give
no decision for the change, as the rules from before these sections do, or cannot be
evaluated, the change is T3 with the rule `unclassified-runbooks-change`.

An approved change merges at the commit that the approvals cover. A change of tier T3 does
not wait for a maintenance window. When `main` moved after the check, the control plane
checks the change again, and the approvals of the earlier commit do not count. A merge that
removes a runbook drops its standing approval. Then the control plane loads the policy at the
new head of `main`, which it reads each time that it needs the policy, and records the event
`policy.reloaded`. A failure of that load ends the work item Failed, and the control plane
does not revert the merge: fix forward with another change.

## The update of this repository

A release of the control plane brings this directory and the runbooks of each installed pack
into the forge, as it brings the platform code (`docs/PLAN.md` section 12, row Forge):

- The release tree is this directory, with the approvals file of the setting of the start
  when it has one, and `jobs/<pack>/` with the runbooks of each installed pack at the
  version of the release.
- The branch `upstream` holds the release tree of the release that the control plane
  imported last. When the tree of a start differs, the control plane commits it on
  `upstream` and opens the pull request "Update the runbooks and the policies to release X"
  from `platform-update/<release>-<commit>`, the three-way merge of the release with `main`.
  The changes of people on `main` stay. A file that both sides changed in ways that do not
  combine keeps the version of `main`; the title, the description and a finding name it.
- The work item has the kind `runbooks-update` and takes the path of a change of this
  repository: the check, the tier of the rules at `main`, the approval of a person, the
  merge and the load of the policy. It never merges without an approval. The update of a
  newer release that waits for approval supersedes an older one that did not merge.
- When an addition or a removal of a pack merges, the control plane also records the
  release tree with the packs of `main` on `upstream`, so the next release merges the
  changed runbooks of a pack with no conflict. The addition and the removal still commit
  the runbooks of the pack, under the approval of their own pull request.
- A repository from before the updates has no `upstream`. The start gives it one at the
  head of `main`, after it moved the runbooks of the first pack to `jobs/<pack>/`, because
  until then only the control plane wrote to `main`. Its first update brings the runbooks
  of each pack that has none, the runbooks of new pack versions and the policies of the
  release. Its rules at `main` have no section for a change of this repository, so that
  update is tier T3.

## The maintenance windows

`policy/maintenance-windows.json` has one key, a list of weekly windows:

```json
{"windows": [
  {"days": ["sat", "sun"], "start": "02:00", "minutes": 120, "time_zone": "Europe/Dublin"}
]}
```

| Key | Value |
|---|---|
| `days` | One or more of `mon`, `tue`, `wed`, `thu`, `fri`, `sat`, `sun`: the days on which the window starts |
| `start` | The start as `HH:MM` on a 24-hour clock in the time zone |
| `minutes` | The length of the window, from 60 to 1440. A window can cross midnight |
| `time_zone` | An IANA name, for example `Europe/Dublin` or `UTC` |

A repository without the file, or with an empty list, has no windows: an approved tier T3
change applies at once. This directory has no file, so the first deployment does not wait.

With one window or more, an approved tier T3 change applies only inside a window:

- When the last approval comes outside a window, the work item goes to the state
  `Scheduled` and waits for the start of the next window.
- When the last approval comes inside a window with 30 minutes or more left, the change
  applies at once. With less than 30 minutes left, it waits for the next window. The
  apply grant of one layer lasts 30 minutes, and one hour on AWS. The rule is for the
  start of the apply: on AWS the apply of one layer, and anywhere an apply of several
  layers, can end after the window.
- When an approver sets a time for the apply, the change applies at the first moment at or
  after that time that is inside a window with 30 minutes or more left.

The control plane reads the file at the head of `main` when the last approval comes and
again when the apply starts. A change that becomes due outside a window waits for the
next window. This happens when the control plane did not run during the window, or when
the file changed during the wait. The control plane issues the grant when the apply
starts, not at the approval. The runner compares the plan with the state at that time. If
the plan is stale, the work item gets a new plan and waits for approval again.

To cancel a change that waits, an approver or an admin rejects it. No decision starts the
apply before the window.

A file that is not valid is an error. This includes text that is not JSON, a key that is
not in the table, a key that comes twice, a missing key, a value outside the table, and
data after the object. While the file is not valid, no tier T3 work item is approved and
no tier T3 change that waits is applied.

Tiers T0, T1 and T2 do not wait for a maintenance window. The first deployment of an
environment does not wait for one: nothing runs there yet.

A change of this file in the forge is a pull request of this repository, as for the other
files ("A change of this repository" below).

## A runbook

A runbook is a routine job that the control plane runs under a standing approval. A person
or a model writes it once. After that, a caller selects it by name and gives values for its
inputs. No caller, human or model, writes a command when the runbook runs.

The definition says what the runbook is. The control plane reads it from the forge at the
head of `main` and checks each request against it before a work item or a grant exists.

```json
{
  "title": "Restart a component",
  "description": "Restart one Paperboat component and wait for the rollout. It changes no data.",
  "tier": "T1",
  "incident_mitigation": true,
  "inputs": {
    "component": {
      "type": "string",
      "description": "The component to restart. Its deployment is in the namespace of the application.",
      "values": ["api", "web", "worker"]
    }
  }
}
```

This is `jobs/paperboat/restart-component.json`. It has no outputs.
`jobs/paperboat/db-backup.json` has two.

| Field | Meaning |
|---|---|
| `title` | The name of the action, in one to five words of letters, digits and `-`. It goes into the title of the work item of a mitigation: "Restart a component (api) to mitigate WI-0007". Optional, but a mitigation for an incident must have it |
| `description` | What the runbook does and what it does not change. Required |
| `tier` | The risk tier that a run needs: `T0` to `T3`. A standing approval covers only `T1`, so the control plane runs only a `T1` runbook |
| `incident_mitigation` | `true` when the Investigator can propose the runbook for an incident. The default is `false`. The Investigator gives one parameter, `component`, so such a runbook must have a `title` and exactly that input. Each value of the input must be the name of a component of the application pack |
| `inputs` | The parameters, by name. A request must give each one and no other |
| `outputs` | The values that the script reports, by name. A run must report each one and no other |

An input has the `type` `string`, a `description` and `values`, the only values that a
request can give. There is no input of free text. An output has a `type` (`string` or
`integer`) and a `description`.

The name of the runbook is the name of the two files: lower-case letters, digits and `-`.
The name of an input or an output has lower-case letters, digits and `_`.

## The script

The script is the steps of the runbook. The runner starts it with this environment:

| Variable | Content |
|---|---|
| `PARAM_<NAME>` | The value of the input `<name>`, with the name in upper case. A mitigation gets `PARAM_COMPONENT`, the name of a component. The script makes the name of the deployment from it |
| `KUBECONFIG` | The file with the short-lived credential of this run |
| `TARGET_APPLICATION` | The namespace of the application on this environment, for example `paperboat` |
| `TARGET_DATA` | The namespace of the data services of the application, for example `clanker-data` on the local target. It is empty when the data services are not in the cluster, as on AWS, GCP and Azure |
| `OUTPUT_FILE` | The file for the outputs. Append one line `name=value` for each output |
| `STATE_DIR` | The state directory of the environment on the runner |

The two targets come from the output `targets` of the layer `40-platform`, as its last
apply wrote it. A script uses them in place of the names of namespaces. A script that
needs a target stops with a message when that target is empty, before it runs a command:

```bash
data="${TARGET_DATA:?is empty: the database of this environment is not in the cluster}"
```

The control plane runs no runbook on an environment whose layer `40-platform` has no
output `targets`.

A script that ends with a status other than 0 fails the run, and its outputs are not read.

## What a run records

- The audit event `runbook.succeeded` has the inputs (`params`), the outputs with their
  declared types (`outputs`), the commit of the runbooks repository, the job and the grant.
- The audit event `runbook.failed` has the inputs and the error.
- The log of the job has a line for each input, each target and each output.

A run fails when the script reports an output that the definition does not declare, does
not report a declared output, or reports text for an integer.

## Checks

`go test ./internal/runbook/ ./internal/runner/` reads the runbooks of the example pack. It fails when
a script has no definition, a definition is not valid, or a script does not use an input
or an output of its definition.
