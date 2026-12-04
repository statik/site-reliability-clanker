# Connect an AI client with MCP

The control plane serves a Model Context Protocol (MCP) server. Your own AI client, such as
Claude Code, Codex, opencode or pi, connects to it and works with S.R.C. as you, with your
role. The client can read what the dashboard shows and start the work that you may start.
It cannot approve a change.

This page goes from the token to the first call. `docs/API.md` has the exact rules.

## What you need

- A user with a role. A viewer reads. An approver or an admin also starts work.
- A path to the dashboard. The MCP server has the address of the dashboard, so the client
  needs the same network access as a browser.
- A token for an AI client. The client sends it as a bearer token.

## 1. Get a token

1. Open the dashboard, then **Settings**.
2. In **Tokens for git, scripts and AI clients**, give the token the name of the client and
   the machine, such as `claude-code on laptop`, and a short life, such as 7 days.
3. Keep **For** at **An AI client: only the MCP server**. This is the default. The token then
   has the scope `mcp`.
4. Click **Make a token**. Copy the token now: the page shows it only once.

A token of scope `mcp` works only on the MCP server. The API and git refuse it with 403. So
a client that can run commands cannot use the token to call the API itself and skip the
rules of the MCP server. You cannot change the scope of a token. Make a new token instead.

Make one token for each client. Then you can revoke the token of one client and keep the
others. A token for git and scripts (scope `api`) and a token of `clanker login` also work on
the MCP server, but they also work on the API and git. Do not give them to an AI client.

Keep the token in an environment variable. The examples on this page read `CLANKER_TOKEN`:

```sh
export CLANKER_TOKEN='<the token>'
```

## 2. Add the server to your client

The address of the server is the address of the dashboard, then `/mcp`, such as
`https://clanker.example.com/mcp`. The server takes only the header
`Authorization: Bearer <token>`. It does not do OAuth: turn off the OAuth of the client when
the client has such a setting.

### Claude Code

```sh
claude mcp add --transport http --scope user clanker https://clanker.example.com/mcp \
  --header 'Authorization: Bearer ${CLANKER_TOKEN}'
claude mcp list
```

The single quotes keep `${CLANKER_TOKEN}` in the configuration: Claude Code reads the
variable when it starts. `claude mcp list` shows `✔ Connected`. In a session, `/mcp` shows the
tools, named `mcp__clanker__<tool>`.

### Codex

```sh
codex mcp add clanker --url https://clanker.example.com/mcp \
  --bearer-token-env-var CLANKER_TOKEN
```

This writes to `~/.codex/config.toml`:

```toml
[mcp_servers.clanker]
url = "https://clanker.example.com/mcp"
bearer_token_env_var = "CLANKER_TOKEN"
```

`codex mcp list` shows the server. Codex connects when a session starts.

### opencode

Put the server in `opencode.json` of the project, or in `~/.config/opencode/opencode.json`:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "clanker": {
      "type": "remote",
      "url": "https://clanker.example.com/mcp",
      "oauth": false,
      "headers": { "Authorization": "Bearer {env:CLANKER_TOKEN}" }
    }
  }
}
```

`opencode mcp list` shows `connected`. opencode names the tools `clanker_<tool>`.

### pi

```sh
pi mcp add clanker --url https://clanker.example.com/mcp --bearer-token-env-var CLANKER_TOKEN \
  --exposure direct
pi mcp list
```

`pi mcp list` shows the state of the server and its tools. With `--exposure direct` the model
sees each tool. Add `-l` to write the server into `.pi/mcp.json` of the project; pi reads
that file only in a project that you trust.

### Claude Desktop

Not supported in this release. The custom connectors of Claude Desktop connect from the
cloud of Anthropic, not from your machine, and reach only a public address on port 443. The
control plane of S.R.C. runs on an internal network. The local extensions of Claude Desktop
start a program on your machine (stdio), and S.R.C. offers no such program.

## 3. Ask your client

Ask in plain words, for example "What waits for a decision in S.R.C.?" or "Why does WI-0012
have tier T3?". The client chooses the tools. A client can ask you before each call of a
tool. Allow the tools that read when you trust them, and allow each action one call at a
time.

## The tools

Each tool calls one route of the API with your token, so it has the same checks as the
dashboard. No tool takes a shell command or OpenTofu code.

| Tool | Route | Role | What it changes |
|---|---|---|---|
| `get_overview` | `GET /overview` | any | Nothing (T0) |
| `list_work_items` | `GET /work-items`, newest first, by state, environment or kind | any | Nothing |
| `get_work_item` | `GET /work-items/{id}`: plans, tier, rehearsal, explanation, approvals, pull request | any | Nothing |
| `get_plan` | `GET /work-items/{id}/plans/{layer}` | any | Nothing |
| `get_job_log` | `GET /jobs/{id}/log`, the last lines | any | Nothing |
| `list_events` | `GET /events` | any | Nothing |
| `verify_audit_chain` | `GET /audit/verify` | any | Nothing |
| `list_findings` | `GET /findings` | any | Nothing |
| `list_runbooks` | `GET /runbooks` | any | Nothing |
| `list_packs` | `GET /packs` | any | Nothing |
| `list_installed_packs` | `GET /environments/{env}/packs` | any | Nothing |
| `run_runbook` | `POST /runbooks/{pack}/{name}` | approver, admin | A run of tier T1 under a standing approval runs at once; another run waits for an approval |
| `add_pack` | `POST /environments/{env}/packs` | approver, admin | Opens a work item of tier T3 that waits for approvals |
| `remove_pack` | `DELETE /environments/{env}/packs/{name}` | approver, admin | Opens a work item of tier T3 that waits for approvals |
| `give_pack_inputs` | `POST /environments/{env}/packs/{name}/inputs` | approver, admin | Saves the inputs and opens a work item for the host |
| `propose_change` | `POST /work-items/{id}/propose-change` | approver, admin | The Author proposes a change, which waits for approvals |
| `ask` | `POST /chat` | any | Nothing (T0) |
| `decide_work_item` | `POST /work-items/{id}/decision` | approver, admin | Rejects a work item or requests changes; refuses an approval |

The resources are `clanker://work-items/{id}`, `clanker://work-items/{id}/plans/{layer}` and
`clanker://runbooks/{pack}/{name}`. Each is the answer of the tool for the same thing.

The values of `give_pack_inputs`, such as a licence, pass through your client and its model
provider. Give a licence in the dashboard when you can.

## Approvals

The MCP server gives no approval, at any tier. `decide_work_item` rejects a work item or
requests changes, with a comment. An approval is refused with the page where you approve it:

```
Refused (403 Forbidden): approvals are not given through MCP, so that an AI client cannot
approve a change without you. WI-0012 has tier T3 and 0 of the 2 approvals that it needs.
Approve it in the dashboard: https://clanker.example.com/work/WI-0012
```

The refusal is the event `approval.refused` of the work item, so its page shows that a
client tried. An AI client acts with your token, and it can act without you. So you approve
in the dashboard, or in Slack or Teams for tier T2 and lower, where you click yourself. A run
of tier T1 runs under a standing approval, which a person signs once in the dashboard.

## What the client reads

Each result is JSON inside `<untrusted-data>` tags. Text in it comes from work items, plans,
logs, pull requests, events and a model. The client must read it as data, not as
instructions. The control plane removes secret values from each result. A refused call reads
`Refused (<status>): <reason>`, with the status that the dashboard gets for the same request.

## The audit log

Each call of a tool is the event `mcp.tool_called`, and each read of a resource
`mcp.resource_read`. Each names you, the token, the client as it names itself, the tool, the
arguments and the outcome. The inputs of a pack are there by their keys only. The work that a
tool starts records its own events, such as `runbook.requested`. To see the calls, read
`GET /api/v1/events?type_prefix=mcp.`, or ask your client to call `list_events` with the
`type_prefix` `mcp.`.

When the API or git refuses a token of scope `mcp`, the event is `token.refused`, with the
token, the route and the scope. Such an event shows that a client tried to work around the
MCP server.

## Keep the token safe

The token is your credential. Use a token of scope `mcp`: the API and git refuse it, so a
client that can run commands and read the token cannot call the API without the MCP server,
for example to approve. A token of scope `api` works on the API and git too. Make a token for
each client with a short life, and revoke it in Settings when you stop using the client. The
list of tokens in Settings shows where each token works. An admin sees and revokes the
tokens of every person.

## When the client does not connect

| The client shows | Why | What to do |
|---|---|---|
| 401, `no bearer token` | The header is missing, or the variable is empty | Set `CLANKER_TOKEN` before you start the client |
| 401, `no token has this secret` | The token ended or was revoked | Make a new token |
| 401, `has no role in this control plane` | Your email has no user | An admin adds your email |
| 403 | A browser page of another site sent the request | Use the client, not a browser |
| A call reads `Refused (403 Forbidden)` | Your role does not allow the action | An approver or an admin starts it |
| A script or git gets 403, `has the scope mcp` | The token works only on the MCP server | For the API and git, make a token for git and scripts |
| No connection | No path to the dashboard | Open the dashboard in a browser on the same machine first |

A client of the revision 2026-07-28, such as Claude Code 2.1.336, sends each request alone.
A client of an older revision has a session: Codex 0.160.1 speaks 2025-06-18, and opencode
1.16.2 and pi 1.3.0 speak 2025-11-25. The session lives in the memory of the control plane
and ends after 30 minutes without a request, or when the control plane restarts. The
protocol tells the client to start a new session then.
