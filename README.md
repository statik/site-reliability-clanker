# site-reliability-clanker

Prototype of an AI site reliability engineer. A dashboard and an agent deploy and maintain a
multi-service application. Each change is OpenTofu code in a pull request. The agent explains
the change in plain language, a human approves it, and a runner applies it with a credential
that exists only for that job.

The managed application is **Paperboat**, a fish rental business: live inventory, fish aging,
deliveries and customer support.

- [Prototype plan](docs/PLAN.md): architecture, use cases, permissions and build order.
- [Handoff](docs/HANDOFF.md): what works now, what is validated only, and what is open.
- [Platform contract](platform/CONTRACT.md): the OpenTofu interface for each cloud.

## Install with the setup wizard

A released `clanker` binary carries the dashboard and the platform code, so it needs no
checkout. Start it with no command, or with `clanker setup`. It opens a wizard in your
browser, on the loopback address only.

```
curl -fsSL -o clanker https://github.com/statik/site-reliability-clanker/releases/latest/download/clanker-darwin-arm64
chmod +x clanker
./clanker
```

The wizard has three targets:

| Target | What the wizard does | Status |
|---|---|---|
| This machine | Checks the tools, takes the model key, starts the control plane. The control plane then plans the first deployment and waits for approval | Runs end to end |
| Your AWS account | Signs in with IAM Identity Center on the access portal of your organization, with an AWS profile, or with the AWS keys of its environment, surveys the account and asks for the network, the names and the tags, the language model and the number of approvers. It shows what it creates and the price of one week. Create puts the images of the release into the account and applies the home of the control plane and `00-bootstrap`. Change or upgrade applies a new release or new settings to an installed environment. Remove takes everything away and lists what is left | Create and Change or upgrade run in a real AWS account. Remove ran only against stand-ins of AWS |
| Your Google Cloud project | Signs in with Google, surveys the project and asks for the network, the subnet, the delegated domain and the access mode (a private network path, or the tunnel below). Create applies the home of the control plane and `00-bootstrap`, starts the core on Compute Engine and makes the runners Cloud Run jobs. Done shows Keycloak and the NS records to add to the parent zone. Remove takes everything away | `clanker install --cloud gcp` runs the same steps, and ran in a real project. The steps of the wizard ran only against stand-ins of Google Cloud. Remove ran only against stand-ins |

The wizard never approves a change. To build the binaries yourself, run `make release`. A
binary that you build has no release: on AWS it builds the images from a checkout.

The command line has the same flows:

```
./bin/clanker install --cloud aws --env NAME --profile PROFILE
./bin/clanker uninstall --cloud aws --env NAME --profile PROFILE

./bin/clanker install --cloud gcp --env NAME --project ID --region REGION \
  --network NETWORK --subnet SUBNET --dns-domain DOMAIN --access network|tunnel
./bin/clanker uninstall --cloud gcp --env NAME
```

After the installation, Done in the wizard shows the address of the dashboard and the two
users of Keycloak, admin and approver, each with the password in a protected field, Show and
Copy. In a terminal, this prints one password and nothing else:

```
./bin/clanker password --env NAME --user admin | pbcopy
```

The command reads the state of the home stack on this machine. It needs no AWS sign-in.

Without `--profile`, the command uses the AWS keys of its environment, or signs in with IAM
Identity Center in the terminal: it prints the page of the access portal and a code, opens the
page, and waits for the approval. `--sso-start-url URL --sso-region REGION` name the portal
when `~/.aws/config` does not. The sign-in stays in memory. A sign-in that ends during a long
step asks for a new one, and the step goes on after it.

A released program deploys its own release on AWS: it copies the runner image and the images
of the application of that release from `ghcr.io` by their digests, and makes the machine
image of the core from the disk image of the same release, which it writes into an EBS
snapshot with the AWS SDK. The digests and the SHA-256 of that disk image are in the program
itself, so the installer trusts no tag and no download that they do not name. It needs
`aws`, and no `ops`, no Docker, no OpenTofu and no checkout. A release runs one pinned
release of OpenTofu (`internal/tofu/opentofu.sums`): the app carries it, and the terminal
binary downloads it once into `~/.clanker/tools/tofu/<version>` and checks it against the
SHA-256 that the binary carries. The providers stay in `~/.clanker/plugin-cache`. Another
Nanos kernel than the one of the release (`--nanos`) is for development and makes the image
with `ops`. `clanker-linux-arm64` is the binary of the core and carries no release, so on a
Linux arm64 machine the installer builds from a checkout.

For development, the AWS flow builds the images from a checkout instead: `--source DIR`, or
the option "Build from a checkout of S.R.C. (development)" of the wizard. A program that
`make build` made has no release and always builds from a checkout, with Docker, `make`, `git`
and `pnpm`, and runs the `tofu` on your `PATH`. The latest release, v0.4.0, is older than
the AWS and Google Cloud flows and has no images. The network must exist. What the flow
creates, and how it is removed, is in `internal/setup/stack/aws/README.md`.

### Google Cloud: the tunnel of the app

On Google Cloud, a person with no private path into the network can reach the dashboard
through an IAP TCP tunnel to the relay port of the core. The core forwards the port to the
internal load balancer on 443. TLS stays end to end, and public DNS does not change. For
this, the home stack has:

- a firewall rule for ingress from `35.235.240.0/20` to TCP 8443, whose only target is the
  core's service account;
- `CLANKER_RELAY_ADDR=0.0.0.0:8443` and `CLANKER_RELAY_TARGET=<load balancer address>:443` in
  the settings of the core.

Each person who uses the tunnel needs `roles/iap.tunnelResourceAccessor` on the project with
the IAM condition `destination.port == 8443`, and `compute.instances.list` (for example
`roles/compute.viewer`). Then:

```
./bin/clanker tunnel --cloud gcp --project ID --zone ZONE --group CORE_GROUP \
  --dashboard src-ENV.example.com --keycloak src-ENV-idp.example.com
```

The command prints the address of a proxy on 127.0.0.1. The proxy tunnels only to those two
names on port 443. In the macOS app (macOS 14 or later), Open Dashboard Through Tunnel… asks
for the same values, runs the command and shows the dashboard in a window that uses the proxy.
A close of the window stops the tunnel. `docs/HANDOFF.md`, "The tunnel of the desktop app on
Google Cloud", has the details and what is not verified yet.

## Run the local demo

You need Docker (running), `tofu`, `kubectl`, `helm`, `kind`, Go, Node 22 and `pnpm`.
The tests also need `opa` and `git`.

The control plane keeps its data in PostgreSQL. On the local target `clanker up` starts a
PostgreSQL container for the data directory. To use another database, set
`CLANKER_DATABASE_URL`. The Go tests start their own PostgreSQL container, or use
`CLANKER_TEST_DATABASE_URL`. `flake.nix` has a dev shell with these tools, but nobody has
run it yet (#497).

```
make demo
```

This command builds the control plane and the dashboard, then starts them. The first start
takes about ten minutes, because it downloads the cluster image.

| Address | What it is |
|---|---|
| http://127.0.0.1:7070 | S.R.C. dashboard |
| http://localhost:8088 | Paperboat, after the first deployment is approved and applied |
| http://127.0.0.1:8025 | Mailpit: the local inbox for notification email |
| http://127.0.0.1:7071 | Webhook sink: the local stand-in for the webhooks of Teams and Discord |

1. Open the dashboard. One work item waits: the blank-slate deployment.
2. Select the user `alice` in the header and approve it. Then select `bob` and approve it.
   The deployment is tier T3, and the demo needs two approvers for tier T3.
3. Open the **Demo** page and run the scenes of the scripted month in order.

### How many people approve a high-risk change

A high-risk (tier T3) change needs one or two approvers. The person who sets up an
environment chooses the number:

| Where | How |
|---|---|
| The wizard | The choice "People who must approve a high-risk (T3) change" on the first page, for both targets. The default is 1: you approve a high-risk change alone, and a runbook run that you ask for. With 2, a second person must approve each one too, and another person approves each runbook run that you ask for |
| `clanker install --cloud aws` | `--t3-approvers 1` or `--t3-approvers 2`. Without the flag the installer keeps the value of `home.tfvars`, or writes 1. The home stack makes the value the parameter `CLANKER_T3_APPROVERS` |
| `clanker up` | The setting `CLANKER_T3_APPROVERS`: 1 or 2. Another value stops the start |

The first start of the control plane writes the number into `policy/approvals.json` of the
`runbooks` repository in its forge. After that start the file in the forge rules, and the
setting changes nothing (see `runbooks/README.md`). Without the setting, as with `make demo`,
the file of `runbooks/` applies: two approvers, so the scripted month shows two-person
approval. On AWS the second user of Keycloak stays an approver (`CLANKER_APPROVER_EMAILS`),
but with one approver nobody needs that user.

To remove the environment, its history and its saved setup:

```
./bin/clanker reset
```

## Approval and questions in Slack

With the Slack app, a person approves or rejects a change of tier T2 or lower in Slack, and
asks S.R.C. about a change in the thread of its request. An admin sets up the app in
**Settings**, **Slack** of the dashboard while the control plane runs. Slack needs no
address of the control plane: the control plane connects to Slack over Socket Mode. The
Slack app is the only way that S.R.C. posts in Slack, and it needs the sign-in of the
control plane. A Teams bot takes approvals in Microsoft Teams. Nothing has run against the
real Slack or a real Teams tenant yet. `ops/chat/README.md` has the setup.

## The agent and the model

The agent uses OpenRouter. Put the key in a file named `.env` in the repository root:

```
OPENROUTER_API_KEY=sk-or-...
```

Without a key, the agent runs in replay mode with recorded responses. To force replay mode
with a key present, set `CLANKER_AGENT_MODE=replay`. The recorded responses pass the eval
scorers, and `scripts/verify/fresh-run.sh` runs the scripted month in replay mode when
`.env` has no key. The runtime stops model calls for the day after 5 USD.

The agent can also use an OpenAI-compatible chat endpoint, for example a model server on the
same host. These settings are environment variables of `clanker up`:

| Setting | Meaning |
|---|---|
| `CLANKER_LLM_BASE_URL` | The base address of the endpoint, for example `http://127.0.0.1:11434/v1`. The agent sends requests to `<base>/chat/completions`. With this setting, the agent does not use OpenRouter and needs no `OPENROUTER_API_KEY`. |
| `CLANKER_LLM_API_KEY` | Optional. The bearer key for the endpoint. |
| `CLANKER_LLM_MODEL` | The model name for every role. |
| `CLANKER_LLM_MODEL_<ROLE>` | The model name for one role. `<ROLE>` is `TRIAGE`, `EXPLAINER`, `AUTHOR`, `INVESTIGATOR` or `REVIEWER`. |

If `CLANKER_LLM_BASE_URL` is set and a role has no model name, `clanker up` stops at the
start with an error. `CLANKER_AGENT_MODE=replay` still forces replay mode. The dashboard and
the audit log show this mode as `local`. The agent waits 10 minutes for one answer of this
endpoint and asks for an answer of at most 8192 tokens.

A call to such an endpoint reports no cost, so the limit of 5 USD does not stop it. The
runtime also stops model calls for the day after 5 million tokens in calls that report no
cost.

The agent can also use Amazon Bedrock in an AWS account, through the Converse API. It needs
no API key: AWS credentials sign each call.

| Setting | Meaning |
|---|---|
| `CLANKER_LLM_PROVIDER` | `bedrock` uses Amazon Bedrock. Without this setting the agent uses `CLANKER_LLM_BASE_URL` or OpenRouter as above. Another value stops `clanker up` at the start. |
| `CLANKER_LLM_REGION` | The region of Bedrock. Without it the agent uses `AWS_REGION`. One of the two is necessary. |
| `CLANKER_LLM_MODEL` | The ID of an inference profile for every role, for example `us.anthropic.claude-sonnet-5-5`. |
| `CLANKER_LLM_MODEL_<ROLE>` | The ID of an inference profile for one role. |

Without a model setting, the Triage and Explainer roles use `us.anthropic.claude-haiku-5-5`,
and the Author, Investigator and Reviewer roles use `us.anthropic.claude-sonnet-5-5`. The
`us.` profiles serve a region in the United States. In another region, set the models to the
profiles of that region, for example `eu.` or `global.`.

The credentials depend on where the control plane runs:

- On AWS, the control plane uses the role of its instance. The home stack gives that role
  `bedrock:InvokeModel` on the chosen inference profiles and on the foundation models that
  they route to. The installer writes the settings to Parameter Store. In the wizard, the
  step Language model of the AWS target offers Amazon Bedrock first: it lists the inference
  profiles of the region and calls each chosen model once with your profile. The command
  line has the same choice: `clanker install --cloud aws --model-provider bedrock`, with
  `--bedrock-model ROLE=ID` for a role that needs another profile.
- On this machine, `clanker up` uses the AWS credentials of the environment: the keys in
  `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, or the AWS profile in `AWS_PROFILE`.
  It reads them once at the start, and stops with an error when it finds none or the
  session of the profile has expired.

The dashboard and the audit log show this mode as `bedrock`. The agent asks for an answer of
at most 16000 tokens, because the thinking of the model counts against the same limit, and
waits 5 minutes for one answer. The cost of each call comes from the on-demand list prices
of the default profiles and of their `global.` profiles. A call to another model records no
cost, so the limit of 5 million tokens applies to it.

The agent can also use Gemini on Vertex AI in a Google Cloud project, through the
OpenAI-compatible route of Vertex AI. It needs no API key: each call carries the access token
of the service account of the instance, which the agent reads from the metadata server. So
this mode works only on Compute Engine.

| Setting | Meaning |
|---|---|
| `CLANKER_LLM_PROVIDER` | `vertex` uses Gemini on Vertex AI. |
| `CLANKER_LLM_PROJECT` | The project that Google bills for each call. Without it the agent uses `GOOGLE_CLOUD_PROJECT`. One of the two is necessary. |
| `CLANKER_LLM_REGION` | The location of Vertex AI, `global` when it is not set. Another location, such as `us-central1`, uses its regional endpoint, which costs 10% more. |
| `CLANKER_LLM_MODEL` | The ID of a Gemini model for every role, for example `gemini-3.5-flash`, without the prefix `google/`. |
| `CLANKER_LLM_MODEL_<ROLE>` | The ID of a Gemini model for one role. |

Without a model setting, the Triage role uses `gemini-3.5-flash-lite`, and the other roles
use `gemini-3.1-pro-preview`. A preview model can stop to answer: Vertex AI then answers 404,
and the agent says to set another model for the role.

On Google Cloud, the home stack writes these settings to Secret Manager:
`CLANKER_LLM_PROVIDER=vertex`, the project of the installation, and the location `global`. A
model goes into the settings only for a role that `clanker install --cloud gcp --vertex-model
ROLE=ID` names. The core calls Vertex AI with the token of its service account, which has the
permission `aiplatform.endpoints.predict` on the project and no other right in Vertex AI.
After phase 1, the installer calls each model of the core once with your sign-in, and stops
with what to do when the Vertex AI API is off, a model is not in the project, or the
sign-in lacks the permission.

The dashboard and the audit log show this mode as `vertex`. A model of Gemini has no approval
power: a mitigation of an incident that Gemini proposes does not run under the standing
approval of its runbook. The incident waits for a person, who starts the runbook on the
incident page or decides another step.

Stop a running control plane before you start `make demo` again: `pkill -f "clanker up"`.

## What is in the repository

| Path | Content |
|---|---|
| `cmd/clanker` | The CLI: `setup` (the wizard), `install`, `uninstall`, `password`, `tunnel`, `login`, `token`, `up`, `preflight`, `bootstrap`, `destroy`, `reset`, `sink`, and the commands that the core and the runners use |
| `internal/` | The control plane: orchestrator, runner, policy, access broker, audit log, forge, notifier, agent, detectors, simulator, HTTP API |
| `web/` | The dashboard (React, Carbon Design System) |
| `platform/` | OpenTofu modules and stacks for `local`, `aws`, `gcp`, `azure` |
| `apps/paperboat` | The managed application, its Helm chart and its releases |
| `packs/` | The application packs: Keycloak, JupyterHub, Coder, Posit Connect (on Kubernetes or a VM) and nginx |
| `runbooks/` | Runbook jobs, the risk tier policy (Rego) and the notification routes |
| `evals/` | Inspect AI evaluations for the agent roles. Results: `evals/RESULTS.md` |
| `site/` | The concept website and the build of the explainer video |
| `ios/` | S.R.C. for iOS, an app to review and approve work from a phone |

## Website, video, evals and iOS app

| Task | Command |
|---|---|
| Preview the website | `cd site && python3 -m http.server 4173`, then open http://127.0.0.1:4173 |
| Export the data and capture the screens | `cd site && node export-data.mjs && node capture.mjs` |
| Render the video | `cd site && ./build-video.sh` |
| Run the evals without a model | `cd evals && ./run.sh mock` |
| Run the evals with the live model (costs about 2 USD) | `cd evals && ./run.sh live` |
| Build and test the iOS app | `ios/build.sh` |
| Run the iOS app in the simulator | `ios/run.sh` |

The video is written to `site/out/explainer.mp4`. The export and the capture need the demo to
run. The video needs only `site/data/month.json` and the ElevenLabs voice (see
`site/README.md`).

## Tests

```
make test
make lint
```

## Status of the cloud targets

The `local` target runs the whole scripted month on one Mac.

On AWS, a test environment has run in a real account since 2026-11-30: the installer and
the wizard with their upgrades, the home stack, `00-bootstrap`, the layers `10-network` to
`50-app`, and the packs Paperboat, JupyterHub and Coder. The removal of an environment ran
only against stand-ins of AWS on one machine (see `scripts/verify/README.md`).

On Google Cloud, a test home has run in a real project since 2026-12-04: phase 1 of the home
stack, the core on Compute Engine (phase 2), `00-bootstrap`, the runners as Cloud Run jobs,
which planned and applied a minimal `10-network`, and Gemini on Vertex AI for the model
roles. The layers `20-cluster` to `50-app` of the `gcp` stack pass `tofu validate` and were
never applied. No removal ran in a real project.

The `azure` stack passes `tofu validate`. `clanker bootstrap` refuses Azure.

See "The AWS installer and the live run" and "The core on Google Cloud" in
`docs/HANDOFF.md`.
