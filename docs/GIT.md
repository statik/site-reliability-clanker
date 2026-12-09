# Propose a change with git

An admin or an approver can change the platform code with their own editor and git. You
clone the platform repository from the control plane, commit on a branch, and push the
branch. The push opens a pull request and a work item. The work item plans, gets its tier,
waits for approval, applies and verifies like every other change.

The same path changes the policy: the approval settings, the tier rules, the maintenance
windows, the notification routes and the runbooks, in the `runbooks` repository. See
"Change a policy" below.

This page goes from the clone to the approval. `docs/API.md` has the exact rules.

## What you need

- A user with the role approver or admin. A viewer can clone, but cannot push.
- A path to the dashboard. git uses the same address as the dashboard, so it needs the same
  network access. If you can open the dashboard in a browser, git can reach the forge.
- A token for git and scripts. git sends it as the password.

## 1. Get a token

Use one of these two ways.

**A token from the dashboard.** This way works with plain git and nothing else.

1. Open the dashboard, then **Settings**.
2. In **Tokens for git, scripts and AI clients**, give the token a name, such as the name of
   your laptop, and a life of 1 to 90 days.
3. Set **For** to **git and scripts: the API and git**. The token then has the scope `api`.
   The default, a token for an AI client, works only on the MCP server, and git refuses it.
4. Click **Make a token**. Copy the token now: the page shows it only once.

**The `clanker` program.** Its tokens work for 12 hours.

```sh
clanker login --server https://clanker.example.com
git config --global credential.https://clanker.example.com.helper '!clanker git-credential'
```

The token acts as you, with your role. If an admin changes your role, the token changes with
it. The control plane keeps only a hash of each token.

To revoke a token, click **Revoke** next to it in Settings. An admin sees and revokes the
tokens of every person.

## 2. Clone the platform repository

The address of the repository is the address of the dashboard, then
`/git/platform-live.git`:

```sh
git clone https://clanker.example.com/git/platform-live.git
cd platform-live
```

git asks for a user name and a password. Give any user name, and the token as the password.
Your credential helper, such as the keychain of macOS, keeps it for the next time.

## 3. Change something on a branch

The name of the branch must start with `propose/`:

```sh
git switch -c propose/more-api-replicas
```

Change a file. For example, set a value of a pack in
`platform/stacks/<cloud>/50-app/terraform.tfvars`, or change a file of a pack in
`apps/<pack>/`. Then commit:

```sh
git commit -am "Run two api replicas"
```

The subject of the commit becomes the title of the pull request and of the work item.

## 4. Push the branch

```sh
git push origin propose/more-api-replicas
```

git shows what the control plane did:

```
remote: Proposed as work item WI-0012 with pull request #7. It plans now, then waits for approval.
remote: Open it: https://clanker.example.com/work/WI-0012
```

The work item names you as the author. It plans the layers that your change touches, with
the same checks as every change: the scope of the packs, the plan guard, the rehearsal of
the permissions on AWS and the tier rules.

## 5. Wait for the approval

The work item waits in **Approvals** with its diff and its plans. The request for approval
in chat and in email names you as the author and names the branch.

- Tier T2 needs one approver. You can approve your own change.
- Tier T3 needs the approvers that `policy/approvals.json` sets, two by default. Your own
  approval does not count. Another person must approve it, unless the settings let one
  person approve alone (`{"t3_approvers": 1}`).
- You can always reject your own change.

After the approvals, the control plane applies the change, verifies it and merges the pull
request into `main`.

## Change it again

Push to the same branch again, also with `--force` after a rebase or an amend. The same work
item plans the new commit. Approvals of the earlier commit do not count any more.

While the work item is approved, applies or verifies, a push to its branch is refused. Push
again after it ends.

When `main` moved after your branch started, the control plane merges `main` into your
branch before it plans. Run `git pull` before your next commit.

## When your branch conflicts with main

When the control plane cannot merge `main` into your branch, for example after an update of
the platform code, the work item goes to ChangesRequested. The push and the work item say
which files conflict. Rebase and push again:

```sh
git fetch origin
git rebase origin/main
git push --force-with-lease origin HEAD:propose/more-api-replicas
```

## Withdraw a change

Reject it on its page, or remove the branch:

```sh
git push origin :propose/more-api-replicas
```

The control plane closes the pull request and ends a waiting work item as Rejected.

## What a push cannot do

The control plane refuses these pushes and says why. git shows the reason as
`! [remote rejected] … (reason)`.

| Push | Why |
|---|---|
| To `main`, `upstream`, `platform-update/*` or another branch of the control plane | Only the control plane writes them, after an approval. Push to `propose/<name>` |
| To a branch `propose/<name>` that another person made | Only its owner pushes to it, force-pushes or removes it. Use a branch of your own |
| Of a tag, of two branches at a time, or to another repository | Push one branch `propose/<name>` of `platform-live` or `runbooks` |
| With no token, or with a token that ended or was revoked | git says "Authentication failed". Make a new token |
| With a token for an AI client (scope `mcp`) | git shows `remote: the token "…" has the scope mcp: it works only on the MCP server at /mcp`. Make a token for git and scripts |
| As a viewer | Only an approver or an admin pushes |

Each push and each refusal is in the audit log with your name: the events `git.pushed` and
`git.push_refused`.

## Change a policy

The `runbooks` repository holds the policy of the control plane (`runbooks/README.md`):

| Path | What it sets |
|---|---|
| `policy/approvals.json` | How many people approve a change of tier T3, and the tiers that a person may approve through MCP |
| `policy/*.rego` | The tier rules and the plan guard |
| `policy/maintenance-windows.json` | When a change of tier T3 applies |
| `notifications/routes.json` | Who is told about which event |
| `jobs/<pack>/` | The runbooks of each application pack |

Clone it, change a file on a branch `propose/<name>`, and push the branch, as for the
platform code:

```sh
git clone https://clanker.example.com/git/runbooks.git
cd runbooks
git switch -c propose/one-approver
printf '{"t3_approvers": 1}\n' > policy/approvals.json
git commit -am "Let one person approve a change of tier T3"
git push origin propose/one-approver
```

git shows the work item:

```
remote: Proposed as work item WI-0014 with pull request #9. It checks the files now, then waits for approval.
```

The work item has the kind `runbooks-change` and no layers. It has no OpenTofu plan:

1. **The check.** The control plane merges `main` into the branch and checks the files as
   it reads them later. The Rego files compile together in strict mode, as `opa check
   --strict` does, and cannot call `http.send`, `net.lookup_ip_addr` or `opa.runtime`.
   The approval settings, the maintenance windows, the notification routes and each runbook
   must parse. When a file does not pass, the push shows the problems, and the work item
   goes to ChangesRequested with them. Fix the branch and push it again.
2. **The tier.** The tier rules at `main` decide it, never the rules of your branch. A
   change of a rule file (`policy/*.rego` that is not a test) is T3. A change of a runbook
   that has a standing approval is T3, because the runbook runs without a new decision. A
   change of the approval settings that lets a person approve tier T2 or T3 through MCP, or
   that lets one person approve tier T3 alone, is T3. Every other change is T2. No rule makes
   a change of this repository less than T2. When the rules at `main` give no decision for
   the change, it is T3.
3. **The approval.** The author rule is the same as for the platform code. A change of tier
   T3 does not wait for a maintenance window: it runs nothing.
4. **The merge.** The control plane merges the pull request at the commit that the
   approvals cover. When `main` moved after the check, it checks the change again, and the
   earlier approvals do not count. A merge that removes a runbook drops its standing
   approval.
5. **The verification.** The control plane loads the policy at the new head of `main`. It
   reads the policy at the head of `main` each time that it needs it, so the new rules and
   settings hold from the merge. The audit event `policy.reloaded` records the commit.

There is no automatic rollback. To undo a change, propose a change that reverts it.
