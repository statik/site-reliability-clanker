# The JupyterHub pack

JupyterHub from the Zero to JupyterHub chart: a hub and a proxy that start one JupyterLab
server for each user. The chart archives are in `charts/`, and the release record of each
version in `releases/` pins its archive by SHA-256. `values/values.yaml` connects the chart
to the objects that the platform makes for the pack (`platform/CONTRACT.md` section 4): the
Secret `jupyterhub-db`, the Secret `jupyterhub-inputs` and the claim `jupyterhub-shared`.

## The sign-in

The hub uses `SharedPasswordAuthenticator`: a person signs in with any user name and the
one shared password. `Authenticator.allow_all` lets each name in.

The shared password is the input `shared-password` of the kind `generated` (#382,
`docs/PACKS.md` D.1). The core makes it from the signing key of its broker with HKDF-SHA256,
32 characters of base64 for URLs, and stores no copy. Each job gets it in the ephemeral
variable `pack_inputs`, and `40-platform` writes it into the Secret `jupyterhub-inputs`
with a write-only argument. The hub reads the key `shared-password` of that Secret as
`SHARED_PASSWORD` when it starts. No plan, state, Helm release or log of the core holds the
value.

A person reads the password in one of two ways:

- As an admin in the dashboard: the Overview, the panel Applications, "Show the sign-in of
  JupyterHub". The value is in a password field with Show and Copy. The core records each
  read as the audit event `pack.credentials_read`, without the value.
- With `clanker password --pack jupyterhub --data DIR` on the local target, or
  `clanker password --pack jupyterhub --cloud aws --env NAME` on AWS.

The value changes only when the signing key of the broker changes. Then the next start of
the core opens the work item of new inputs (`pack-inputs`), which writes the Secret again
and runs `restart-component` on the hub (`docs/PACKS.md` D.4).

## An install with the random password from before #382

Before #382 the password was `random_password.generated["shared-password"]` of `50-app`, in
the Secret `jupyterhub-generated`. The first core with this version of the pack moves an
installed JupyterHub to the derived password:

1. At its start the core derives the password and gives it to every job. The dashboard
   shows it at once, but the hub still accepts only the old random password until step 3.
2. The core opens the update of the platform code (`platform-update`). Its pull request
   brings the new values files, which read `jupyterhub-inputs`. The output
   `pack_inputs_revision` of `40-platform` has no revision of JupyterHub, so the work item
   plans `40-platform` before `50-app`, and its description says why.
3. After the approval, `40-platform` creates `jupyterhub-inputs` (1 to add). `50-app`
   removes `jupyterhub-generated` from the release `jupyterhub-platform`, destroys the
   random value, and upgrades the release `jupyterhub`: the hub has a new pod template, so
   a new hub pod starts with the derived password. The proxy keeps running.
4. The old random password no longer signs in. Give the people who use the hub the value
   from the dashboard.

Approve the update before you give out the value of the dashboard. The core does not roll
back an update of the platform code; the old random value is gone after step 3.

## What ran on kind

With a separate environment name, network and ports, in replay mode:

- An install with the core of `main` from before #382: blank slate of 5.5.4 `Done`, and a
  sign-in with the random password of `jupyterhub-generated` passed. The core of this
  branch on the same data directory opened the platform update with the layers
  `40-platform` and `50-app`. Its plans: `40-platform` 1 to add; `50-app` 2 to change and 1
  to destroy. After the approval it ended `Done`. The hub pod had a new UID,
  `jupyterhub-generated` and the random value in the state of `50-app` were gone, the
  value of the API was the value of `jupyterhub-inputs`, a sign-in with it passed, and a
  sign-in with the old random password was refused. No work item of new inputs opened. The
  value was in no line of the core log, no file of the data directory, no Helm release of
  the namespace and no row of the core database.
- A new environment: the blank slate of 5.5.4 ended `Done`. `40-platform` created
  `jupyterhub-inputs`, and `50-app` made no random value. The value of the API was the value
  of `jupyterhub-inputs` and of `clanker password --pack jupyterhub --data DIR`, and it
  signed in.
- Not run on AWS.
