# The Keycloak pack

One Keycloak server on PostgreSQL, from the chart of this pack in `chart/`, which reads the
values of the platform (`platform/CONTRACT.md` section 4). The release record of each
version in `releases/` pins the image by digest. The extras chart sets the password of the
temporary administrator.

## The temporary administrator and its password

Keycloak makes the temporary administrator `admin` of the realm master at the first start
of an empty database, from `KC_BOOTSTRAP_ADMIN_USERNAME` and `KC_BOOTSTRAP_ADMIN_PASSWORD`.
The Keycloak guide "Bootstrapping and recovering an admin account" says that these accounts
are made "only during the initial start of the Keycloak server when the master realm
doesn't exist yet". Two passwords are in the namespace:

| Password | Where | What it is |
|---|---|---|
| The first password | `admin-password` of the Secret `keycloak-generated` | A random value of `deploy.secrets`, which `50-app` makes. The Deployment gives it to Keycloak as `KC_BOOTSTRAP_ADMIN_PASSWORD` |
| The password of the core | `admin-password` of the Secret `keycloak-inputs` | The generated input of the manifest, which the core makes from the signing key of its broker (`docs/PACKS.md` D.1) and `40-platform` writes |

The Job `keycloak-admin-password` of the extras chart runs `extras/scripts/admin-password.sh`
after each install and upgrade of the extras release. It talks to Keycloak through the
Service `keycloak` of the namespace, with password grants of the client `admin-cli` of the
realm master:

1. When the password of the core signs in, it changes nothing.
2. When the first password signs in, it finds the ID of `admin` and sets the password of
   the core with `PUT /admin/realms/master/users/{id}/reset-password` (not temporary), in
   the session of that sign-in. Then it signs in with the password of the core.
3. When neither signs in, a person set the password or removed `admin`. The Job changes
   nothing, never makes the user again, and succeeds.

A new install and an install from before #387 take the same steps, so every blank slate
runs the change of step 2. Keycloak answers a wrong password, and a user that does not
exist, with 400 `invalid_grant` "Invalid user credentials", not with 401.

`kc.sh bootstrap-admin` is not the step of the Job. The same guide says that "all the
Keycloak nodes need to be stopped prior to using this command", and the command makes a new
temporary administrator: for a user name that exists it makes nothing (`ApplianceBootstrap`
catches `ModelDuplicateException` and logs that the user exists). So it cannot set the
password of `admin` while Keycloak runs. The admin API needs only the first password,
which the Job has.

An admin reads the password in the dashboard: the Overview, the panel Applications, "Show
the sign-in of Keycloak". Before it answers, the core signs in as `admin` with the value
through the route (`POST /realms/master/protocol/openid-connect/token`, the sign-in of the
input in `pack.json`). The answer has the value and the user, and the read writes the audit
event `pack.credentials_read` without the value. When Keycloak refuses the value (400, 401
or 403), the answer is 409 and has no value; when the core cannot tell, it is 502 and has
no value. Each read makes a session of `admin-cli` for `admin` in the realm master, which
the session lifetimes of the realm end. `clanker password --pack keycloak` prints the value
of the core without a check.

## A password that a person changed

The dashboard never shows a password that does not sign in, and the core never takes the
account back:

- The Job changes the password only from the first password, which it proves by a sign-in.
  Keycloak tells a person to make a permanent administrator and to remove the temporary
  one. A Job that set the password at each apply, or made `admin` again, would undo that.
- The check at each read is the only step that sees a change after the last apply, so the
  dashboard asks Keycloak each time.

Brute force detection is off in the realm master by default. When a person turns it on,
each refused check of the dashboard counts as a failed sign-in of `admin`.

To give the account back to the core, set the password of `admin` to the value of
`clanker password --pack keycloak` in the admin console. After a change of the signing key
of the broker, the password of the core changes and Keycloak keeps the old one; set it in
the same way.

## An install from before #387

Before #387 `admin` had the first password only, and the dashboard showed nothing. The first
core with this version of the pack moves it:

1. At its start the core opens the update of the platform code. Its pull request brings
   the extras chart and `extras = true` in `app-keycloak.tf`. The pack now has the input
   `admin-password`, so its inputs differ from the last apply of `40-platform`, and the
   work item plans `40-platform` before `50-app` (`docs/PACKS.md` D.4).
2. `40-platform` creates `keycloak-inputs`. `50-app` installs the release
   `keycloak-extras`; the release `keycloak` does not change, so Keycloak does not restart.
   The Job takes step 2 above.
3. Until the Job ran, the dashboard says that the value does not sign in.

The change does not end the sessions of `admin`.

## What ran

In Docker, not on kind or AWS: the image `quay.io/keycloak/keycloak:26.8.2` of the release
record on PostgreSQL 17 with `KC_HOSTNAME` set to another address than the one of the Job,
and the script as the Job runs it (the pinned curl image, user 100, a read-only root file
system).

- Keycloak started with the first password, which signed in (200). The Job set the
  password of the core: it signed in (200), and the first password did not (400). The Job
  again: "admin has the password of the core".
- A person changed the password: the Job left it. The password of the person signed in,
  and the password of the core did not.
- A person made another user and removed `admin`: the Job succeeded and changed nothing,
  and `admin` with the password of the core did not sign in (400).
- The check of the core (`POST .../packs/keycloak/credentials`) against a new Keycloak
  after the Job: the password of the core gave 200 with the value and the user, and the
  first password 409.
