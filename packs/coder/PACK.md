# The Coder pack

Coder from its published chart and image: the control plane coderd, and the workspaces that
its templates start in the namespace `coder-workloads`. The release record of each version
in `releases/` pins the chart and the image by digest. The extras chart makes the first
user, which the Coder chart does not make.

## The first user and its password

The first user of Coder is the owner `admin`, with the email address `admin@example.com`.
The Coder sign-in page asks for the email address. Two passwords are in the namespace:

| Password | Where | What it is |
|---|---|---|
| The first password | `first-user-password` of the Secret `coder-generated` | A random value of `deploy.secrets`, which `50-app` makes |
| The password of the core | `admin-password` of the Secret `coder-inputs` | The generated input of the manifest, which the core makes from the signing key of its broker (`docs/PACKS.md` D.1) and `40-platform` writes |

The Job `coder-first-user` of the extras chart runs `extras/scripts/first-user.sh` after
each install and upgrade of the extras release. It talks to coderd through the Service
`coder` of the namespace:

1. While Coder has no user, it makes `admin` with the first password
   (`POST /api/v2/users/first`).
2. When the password of the core signs in (`POST /api/v2/users/login`), it changes nothing.
3. When the first password signs in, it changes the password to the password of the core
   (`PUT /api/v2/users/me/password`) and signs in with it again. Coder ends every session
   and every token of `admin` when its password changes.
4. When neither signs in, a person set the password. The Job changes nothing and succeeds.

A new install and an install from before #387 take the same steps, so every blank slate
runs the change of step 3.

An admin reads the password in the dashboard: the Overview, the panel Applications, "Show
the sign-in of Coder". Before it answers, the core signs in to Coder as `admin@example.com`
with the value, at the address of the pack (the sign-in of the input in `pack.json`). The
answer has the value and the user, and the read writes the audit event
`pack.credentials_read` without the value. When Coder refuses the value (400, 401 or 403),
the answer is 409 and has no value; when the core cannot tell (no answer, another status, a
redirect), it is 502 and has no value. Each read signs in once: Coder records a login of
`admin` in its audit log, and the session ends after 24 hours, the default session lifetime
of Coder. `clanker password --pack coder` prints the value of the core without a check.

## A password that a person changed

The dashboard never shows a password that does not sign in, and the core never takes the
account back:

- The Job changes the password only from the first password, which it proves by a sign-in.
  It does not set the password of the core over a password that a person chose: that
  person meant the change, and the next apply of the pack would undo it without a word.
- The check at each read is the only step that sees a change after the last apply, so the
  dashboard asks Coder each time.

To give the account back to the core, sign in with the password that the person set and
change it to the value of `clanker password --pack coder`. A person who lost every password
of `admin` resets it in the pod of coderd with `coder reset-password admin`, which writes the
database directly.

A change of the signing key of the broker changes the password of the core. Coder keeps the
old value, and the core keeps no copy of it, so the dashboard then says that the value does
not sign in. Reset the password in the pod of coderd as above, to the value of
`clanker password --pack coder`.

## An install from before #387

Before #387 the first user had the first password only, and the dashboard showed nothing.
The first core with this version of the pack moves it:

1. At its start the core opens the update of the platform code. Its pull request brings
   the extras chart 0.2.0. The pack now has the input `admin-password`, so its inputs
   differ from the last apply of `40-platform`, and the work item plans `40-platform`
   before `50-app` (`docs/PACKS.md` D.4).
2. `40-platform` creates `coder-inputs`. `50-app` upgrades the release `coder-extras`
   (chart 0.1.0 to 0.2.0; coderd does not restart), and the Job takes step 3 above.
3. Until the Job ran, the dashboard says that the value does not sign in.

The change in step 3 ends every session and token of `admin`: the browser and CLI sessions,
the tokens of `coder tokens create`, and the session token in each workspace of `admin`
until its next build. Sign in again with the value of the dashboard.

`coder reset-password` is not the step of the Job: it connects to the database, it needs
the image of the release that runs (it refuses a database at another migration), and the
extras chart gets neither the image of the release record nor the database Secret. The API
needs only the first password, which the Job has.

## What ran

In Docker, not on kind or AWS: the image `ghcr.io/coder/coder:v2.38.11` of the release
record on PostgreSQL 17, and the script as the Job runs it (the pinned curl image, user 100,
a read-only root file system).

- An empty database: the Job made `admin` with the first password and changed it. The
  password of the core signed in (201) and the first password did not (401). The Job again:
  "admin has the password of the core".
- A person changed the password: the Job left it. The password of the person signed in,
  and the password of the core did not.
- An install from before #387, made by the Job of `main`: a token of `admin` worked (200).
  The Job of this version changed the password; the password of the core signed in, the
  first password and the token were refused (401).
- The check of the core (`POST .../packs/coder/credentials`) against that Coder: the
  password of the core gave 200 with the value and the user, the first password 409, and a
  closed port 502.
