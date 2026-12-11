# Chat apps for approval in Slack and Microsoft Teams

With these apps a person approves or rejects a change of tier T2 or lower inside the chat. A
tier T3 change shows its summary and a link, and is decided on the dashboard. In Slack a
person can also ask S.R.C. about the change in the thread of its request.

**Nothing has run against the real Slack or a real Teams tenant yet.** The code ran only
against a fake Slack (`internal/chatops/slacktest`), a fake Bot Connector and test keys.
Expect to correct details at the first real installation.

Chat approval needs the sign-in of the control plane (`CLANKER_OIDC_ISSUER` and the other
sign-in settings), because a person links a chat account through it. The control plane
does not start when a chat app is configured and the sign-in is not.

People open the link page in a browser, so `CLANKER_PUBLIC_URL` must be the address of the
dashboard as a browser opens it, for both platforms.

## How a person uses it

1. The app posts a request for approval in the channel.
2. The first time a person clicks Approve or Reject, nothing is decided. The person gets a
   private answer with a link. The link works once and for ten minutes.
3. The person opens the link, signs in to the control plane, checks the chat account and
   the email address on the page, and confirms.
4. The person clicks again. The decision is recorded as the user with that email address.
   The role of that user decides whether the person can approve.
5. The message changes for everybody: it shows who decided and when, and has no decision
   button.

A person sees and removes the linked accounts at `CLANKER_PUBLIC_URL/auth/chat-link`.

In Slack, Reject opens a form, and the person must give a reason. In Teams a rejection has
a fixed comment, because a button of a card has no text field. To give a reason there,
reject on the dashboard.

## Slack

The Slack app is the only way that S.R.C. posts in Slack. With no app, nothing goes to
Slack: a notification for Slack is recorded as skipped. With the app, every Slack
notification is a message of the app in its channel, and a request for approval has
buttons.

The app needs no address that Slack can reach. The control plane opens a Socket Mode
connection to Slack (a WebSocket) with the app-level token, and each click and mention
comes over that connection. The control plane needs only outbound HTTPS to `slack.com`.

### Set up the app

An admin sets up the app in the dashboard, in **Settings**, **Slack**, while the control
plane runs. No restart is needed.

1. **Create.** The page shows the manifest of the app, with a copy button and a download,
   and the button **Create the Slack app**, which opens Slack with the manifest filled in.
   The manifest turns Socket Mode on and has no request URL. It asks for the bot scopes
   `chat:write`, `channels:read`, `groups:read`, `channels:join` and `app_mentions:read`,
   and for the events `app_mention`, `app_uninstalled` and `tokens_revoked`. The app and
   its bot user have the name `S.R.C. <env>`, cut to 35 characters, the limit of Slack.
2. **Install and paste.** Install the app to the workspace, and copy the **Bot User OAuth
   Token** (`xoxb-`) in **OAuth & Permissions**. In **Basic Information**, **App-Level
   Tokens**, generate a token with the scope `connections:write` (`xapp-`). Paste the two
   tokens and select **Check**. The page shows the workspace, the app, the bot user, and a
   warning when Slack counts another connection of the app. The check lasts 15 minutes: the
   page counts down, and at the end it goes back to this step.
3. **Channel.** Choose a channel where the app is a member. **Join** adds the app to a
   public channel. For a private channel, type `/invite @<bot>` in the channel in Slack,
   then select **Refresh**. A channel shared with another organization (Slack Connect) is
   refused.
4. **Test and save.** **Send a test message** posts a message with a Confirm button. Click
   Confirm in Slack: the page shows "Click received from <account>". Then select **Save**.
   Save writes the three Slack settings into the store of the target (see "Secrets") and
   turns the app on.

After the setup the page shows the status: the workspace, the channel, the time since the
connection opened, the reconnects in the last 24 hours, the last error and the warning.
An admin has **Change channel** (steps 3 and 4), **Replace tokens** (steps 2 to 4) and
**Disconnect**, which asks first. Disconnect stops the app, revokes its bot token and clears
the three settings; then nothing goes to Slack. When the control plane does not write its
Slack settings (`writable: false`), these buttons are off and the page says why. Other
people see only the status.

Without the dashboard: open https://api.slack.com/apps, select **Create New App**, then
**From a manifest**, and paste `slack/manifest.yaml`. Do step 2 in Slack, then give the two
tokens and the channel to the control plane with the Slack settings of the API below, or as
these settings before it starts:

| Setting | Value |
|---|---|
| `CLANKER_SLACK_BOT_TOKEN` | **OAuth & Permissions**, **Bot User OAuth Token** (`xoxb-`). A secret |
| `CLANKER_SLACK_APP_TOKEN` | The app-level token of step 2 (`xapp-`). A secret |
| `CLANKER_SLACK_CHANNEL` | The ID of the channel, for example `C0123456789` |

The control plane does not start when a saved token has the wrong prefix, for example when
the two tokens are swapped.

`slack/manifest.yaml` is the manifest of the environment `local`. The manifest of another
environment differs only in the name. A test of `internal/chatops` fails when the file and
the manifest of the control plane differ. The keys and the limits of the manifest are from
the app manifest reference (https://docs.slack.dev/reference/app-manifest). The link of
**Create the Slack app** is from "Configuring apps with app manifests"
(https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests):
`https://api.slack.com/apps?new_app=1&manifest_json=<manifest>`, with the manifest
URL-encoded. The control plane encodes a space as `%20`.

### Requests and decisions in Slack

The request for approval has the title, the sentence and these fields, with the values of
the page of the work item: Environment, Layer, Tier, Destroys or replaces (the number and
at most 10 names), Approvals (such as "0 of 1"), and Proposed by and Branch for a change
that a person pushed. Below them are the first 10 characters of the commit, the first 12
of the binding and the time of the request. The buttons are Approve, Reject, Ask and Open
in S.R.C. A request of tier T3 has only Ask and Open in S.R.C. Ask stays on a request that
is over.

- **Approve** shows a dialog of Slack before it sends the click. The dialog repeats what
  the plans destroy or replace, or says that they destroy nothing.
- **Reject** opens a form. The person chooses Reject or Request changes, and must give a
  reason. A run of a runbook offers Reject alone, as its page on the dashboard does. A
  form with no reason stays open with an error, and decides nothing. The reason is the
  comment of the decision. The control plane checks the click before it opens the form: a
  request that is over, for example because the plan changed, gets an answer and no form.
- After a decision in Slack, the app posts it in the thread of the request, such as
  "Approved by Alice Ng." or "Rejected by Alice Ng: not in the freeze", and the request
  shows the outcome, Ask and the link. The person who decided gets the result in a message
  that only that person sees.
- A decision on the dashboard, through MCP or in Microsoft Teams also goes into the thread
  of the newest request of the work item in Slack, such as "Approved by Bob Okafor on the
  dashboard.", "Changes requested by Alice Ng through MCP with claude-code: pin the
  version" or "Approved by Alice Ng in Microsoft Teams.". A decision through the API from
  the phone app or with an API token also reads "on the dashboard". The core posts the
  reply when it sees the event `approval.recorded`; a reply can be missing when the core
  loses the event, and the request still changes.
- A click or a form from another workspace than the one of the app decides nothing and
  records `chat.refused` by `chatops`. A click gets an answer. A form stays open with an
  error.

Every other notification for Slack is a message of the app with the title, the text, the
facts and Open in S.R.C., and no button that decides.

### Ask in Slack

A person asks S.R.C. about the work item of a request in the thread of the request:

- **Ask** on the request opens a form with one question, at most 2000 characters. The
  core checks the workspace, the link and the role first, as for Reject. The answer goes
  into the thread: the app posts "*Alice Ng asked:* the question" with "Working…" at once,
  then puts the answer in its place.
- **A mention of the app** in a reply in the thread of a request is a question too. The app
  posts "Working…" in the thread, then puts the answer in its place. A mention outside the
  thread of a request gets a hint, which only the person sees: ask in the thread of a
  request.

The answer comes from the Ask of the page of the work item, from the records of that work
item only, because everybody in the channel reads it: a question about other work, such as
what waits for approval, gets the records of the work item. The question and the answer
are also in the Ask of the page of the work item. The answer is scrubbed as a notification
is. An answer longer than a Slack message (4000 characters) is cut, with a link to the page
of the work item. The model calls count against the same daily limits as the Ask of the
dashboard, and a question after the limit gets an answer that says so. In replay mode the
answer is the list of the records.

Only a linked account can ask: an account with no link gets the link, which only the
person sees, and any role can ask. A person can ask 10 questions an hour in chat. A question
over the limit gets the time to wait, which only the person sees. Each question records
`chat.asked` with the person, the work item, the way (`form` or `mention`) and the length of
the question, never the question or the answer. The Ask path of the agent records
`agent.answered` with the question, as on the dashboard.

### The Slack settings of the API

An admin sets up, changes and removes the Slack app while the control plane runs, with no
restart. Every signed-in person reads the status. The routes are below
`/api/v1/settings/slack`. A route that changes Slack needs the role admin:

| Route | What it does |
|---|---|
| `GET /api/v1/settings/slack` | The status: not configured, connecting, connected or disconnected; the workspace, the app, the bot user and its handle, the channel, the time since the connection opened, the reconnects in the last 24 hours, the last error, the newest test, and a warning when Slack counts more Socket Mode connections of the app than the control plane holds. Any signed-in person |
| `GET .../manifest` | The app manifest for the environment of the control plane, and `create_url`, the link that creates the app in Slack from it. Admin |
| `POST .../check` | `{"bot_token", "app_token"}`. Checks the prefixes, then `auth.test` (the workspace and the bot user), then `apps.connections.open` and its hello. Refuses an install across an organization, and two tokens of two apps. Answers the ID of a draft: the tokens stay in memory for 15 minutes, and nothing is written |
| `POST .../channels` | `{"draft"}`. The public channels and the private channels of the app (`conversations.list`), with the number of members, whether the app is a member, and whether the channel is shared with another organization (Slack Connect) |
| `POST .../join` | `{"draft", "channel"}`. The app joins a public channel (`conversations.join`). A private channel needs `/invite @<app>` in Slack |
| `POST .../test` | `{"draft", "channel"}`. Posts a test message with a Confirm button. The status shows "Click received from <account>" after the click. The app of a draft runs in the channel until the draft ends, so that the click comes |
| `POST .../save` | `{"draft", "channel"}`. Writes the three settings and turns the app on. The connection of the test stays. With a new check, it replaces the tokens: after the new app runs, it revokes the bot token before, unless the new app has the same bot token or one of the same bot user, which a revocation would deactivate |
| `POST .../channel` | `{"channel"}`. Moves the saved app to another channel |
| `POST .../disconnect` | Stops the app, revokes the bot token with `auth.revoke`, and clears the three settings |

The ID of a draft goes in the body, because it stands for two tokens for 15 minutes. One
draft exists at a time: a new check ends the one before. A channel must be a member channel
of the app for a test, a save and a change, and a shared channel (Slack Connect) is refused.
When a write of the settings fails, the control plane writes the settings before back, so
that the store never holds a part of an app.

Disconnect revokes only the bot token. The page of `auth.revoke`
(https://docs.slack.dev/reference/methods/auth.revoke) names bot and user tokens, and no
app-level token, and no other page of the Slack documentation names a method that revokes
one. So delete the app-level token in **Basic Information** of the app, or delete the app.
The answer of Disconnect says so. Revoking a bot token deactivates the bot user and removes
it from its channels, and does not uninstall the app.

The audit events: `chat.slack_configured`, `chat.slack_channel_changed`,
`chat.slack_tested`, `chat.slack_disconnected`, `chat.slack_revoked` and
`chat.slack_connection_failed`. Each names the actor, the workspace, the app and the
channel, and none holds a token.

### The connection

- The control plane acknowledges each envelope of Slack at once, and decides the click
  after that. It drops an envelope that it got before.
- It pings Slack every 30 seconds. When Slack asks for a new connection, it opens the new
  one before the old one closes. After a lost connection it tries again, with a random
  wait that grows up to 60 seconds.
- It stops and does not try again when Slack refuses a token (`invalid_auth`,
  `token_revoked`, `account_inactive`), turns Socket Mode off (`link_disabled`), revokes
  the bot token (the event `tokens_revoked`) or uninstalls the app (`app_uninstalled`).
  Slack then shows Disconnected in the status, with the reason, and the audit log has
  `chat.slack_disconnected` by `chatops`. Fix the app, check the tokens and save again.
  Until then nothing goes to Slack.
- After 5 minutes with no connection, the audit log gets `chat.slack_connection_failed`,
  once for each loss.
- When Slack answers a call of the Web API with 429, the control plane waits as
  `Retry-After` asks, for 30 seconds at most, and tries 3 times at most.
- The posts of the app wait for their turn in each channel: one message a second in a
  channel, as Slack allows (https://docs.slack.dev/apis/web-api/rate-limits, read on
  2026-12-10). The posts of two channels do not wait for each other.

### Sources, checks and limits

The sources (docs.slack.dev, read on 2026-12-10): the confirmation dialog object, the
pages of modals, `views.open`, the view_submission payload, `chat.postEphemeral`, the
acknowledgement of an envelope with a payload in Socket Mode, the block_actions payload
(the container of a click), the event `app_mention`, `chat.update` and "Retrieving
messages" (`thread_ts` of a reply). Not confirmed by a real Slack: the shape of the chosen
radio button in the state of a view_submission, which comes from the types of the Node SDK
of Slack, and that the event `app_mention` of a reply in a thread has `thread_ts`, which
its reference page does not show.

`CLANKER_SLACK_API_URL` is the address of the Slack Web API. Set it only for a check with a
stand-in for Slack (`scripts/verify/chat_check.py` and `slack_admin_check.py`). Without it
the app calls the real Slack. `CLANKER_TEST_SLACK_ASKS_PER_HOUR` (1 to 10) lowers the
number of questions of a person in an hour for `chat_check.py`. The core takes it only with
`CLANKER_SLACK_API_URL` on the loopback interface, and Parameter Store and Secret Manager
cannot give it.

Limits: the app must be installed in one workspace. An installation for a whole Enterprise
Grid organization is refused. The app posts in one channel.

## Microsoft Teams

1. Create an **Azure Bot** resource with the app type **Single Tenant**. Microsoft does not
   let you create a multi-tenant bot any more.
2. Set its messaging endpoint to `CLANKER_PUBLIC_URL/chat/teams/messages`.
3. Add the channel **Microsoft Teams** to the bot.
4. Create a client secret for the app registration of the bot.
5. Give the control plane these settings:

| Setting | Value |
|---|---|
| `CLANKER_TEAMS_APP_ID` | The Microsoft app ID of the bot |
| `CLANKER_TEAMS_APP_SECRET` | The client secret. A secret |
| `CLANKER_TEAMS_TENANT_ID` | The ID of the Microsoft Entra tenant |

6. Build the app package:
   - In `teams/manifest.json`, replace both `REPLACE-WITH-CLANKER_TEAMS_APP_ID` values with
     the app ID, and replace the name and the three addresses of the developer.
   - Add two icons to the `teams` directory. This repository has none, because the
     product has no brand assets for Teams. `color.png` is a full color PNG of 192 by 192
     pixels. `outline.png` is a PNG of 32 by 32 pixels with a white outline on a
     transparent background.
   - Make a zip file with `manifest.json` and the two icons at the top level:
     `cd ops/chat/teams && zip clanker-teams.zip manifest.json color.png outline.png`
7. In Teams, select **Apps**, **Manage your apps**, **Upload an app**, **Upload a custom
   app**, and select the zip file. An admin of the tenant must allow custom apps first.
8. Add the app to the team and the channel for the requests. The bot learns the channel
   from this step. Until then, each Teams notification fails with a message that says so.

With the three settings the bot takes the place of `CLANKER_TEAMS_WEBHOOK`.

Limits:

- The bot posts to one channel: the one where the app was added last.
- The bot cannot post in a private channel.
- These points come from the documentation and from memory, and no real tenant confirmed
  them: the form of the request that starts a thread in a channel, that a click on a card
  reaches the bot with the Entra object ID and the tenant ID of the person, and whether
  the manifest needs `validDomains` for the link button.

## Secrets

The control plane reads the three Slack settings when it starts, with its other settings,
from the store of its target:

| Target | Store |
|---|---|
| AWS | The SecureString parameters `/src/<env>/CLANKER_SLACK_BOT_TOKEN`, `/src/<env>/CLANKER_SLACK_APP_TOKEN` and `/src/<env>/CLANKER_SLACK_CHANNEL`, with the key of the settings. The home stack makes them with a placeholder, and the control plane reads the placeholder as no setting |
| Google Cloud | The secrets `clanker-<env>-CLANKER_SLACK_BOT_TOKEN`, `clanker-<env>-CLANKER_SLACK_APP_TOKEN` and `clanker-<env>-CLANKER_SLACK_CHANNEL`. The home stack makes them with no version, and a secret with no enabled version is no setting |
| Local | `<data dir>/secrets.env`, or the environment. A variable of the environment, or a line of `.env` in the source directory, wins over `secrets.env` |

An empty value is no setting on each target.

The control plane may write these three settings, and no other setting
(`internal/ownsettings`). A write refuses another name, an empty value and a value with a
character that is not a letter, a digit, `.`, `_` or `-`. No error and no log line holds a
value.

- AWS: of the parameters below `/src/<env>`, the role of the core may write only these
  three (`ssm:PutParameter`). It may encrypt with the key of the settings
  (`kms:Encrypt`, `kms:GenerateDataKey`) through Parameter Store for these three, in its
  policy and in the key policy. The writer clears a setting by writing the placeholder
  back, so the role has no right to delete. Parameter Store keeps the values before in the
  history of the parameter. The role of the core cannot read that history, but a person
  with `ssm:GetParameterHistory` and the right to decrypt with the key can. Revoke a token
  in Slack when you replace or remove it.
- Google Cloud: the service account of the core has the custom role
  `clanker_<env>_core_settings` on the three secrets only. It adds, lists and destroys
  versions. The writer clears a setting by destroying every version. A new value keeps the
  versions before it until then.
- Local: the control plane writes `secrets.env` and keeps its other lines. It writes a new
  file with mode 0600 in the same directory and renames it over the old one.

The Slack settings of the API call these writers. On the local target a Slack setting in
the environment, or in `.env` of the source directory, wins over `secrets.env` at each start,
so a change through the API would not last, and the app would come back after Disconnect.
So the control plane then writes no Slack setting: the status says `writable: false`, each
change is refused, and the log says which settings the environment sets. A value of the
environment that is the value in `secrets.env` counts as read from `secrets.env`. The tokens
must not be in `Env` of an image for a cloud account.

The scrubber removes text with the shape of a Slack token (`xoxb-`, `xoxp-`, `xoxa-`,
`xoxr-`, `xoxe-` and `xapp-`) before text goes to a model or to a notification.
