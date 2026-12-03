# The Posit Connect VM pack

Posit Connect publishes the work of R and Python users: Shiny applications, APIs,
documents and notebooks. This pack installs Connect from Posit's Debian packages on a
machine of its own on AWS (`docs/PACKS.md` part E). `packs/connect` installs Connect on
Kubernetes instead.

This version installs Connect, brings its licence, and makes its first administrator. It
has no route yet (`docs/PACKS.md` E.16): the port of Connect stays closed to the network.

## The licence

**Decided 2026-12-03 by the owner (#383):** Connect needs a licence, and a trial licence of
Posit is a licence like any other. The pack can be added before the licence arrives.

| The person has | What to give | Where |
|---|---|---|
| A licence of Connect | The licence file (`.lic`), which Posit recommends, or the licence key | With the pack, or later with "Give a licence" |
| No licence yet, and wants to evaluate Connect | Request Posit's free 30-day trial licence at <https://posit.co/trial-license/>, then give its file or its key | With the pack, or later with "Give a licence" |

A file needs no network. A key needs outbound HTTPS from the machine to Posit's licence
service (Posit names `www.wyday.com:443`).

**Why there is no automatic evaluation.** The first live run installed Connect 2026.11.1
with no licence. The licence manager of the package logged that the licence service has no
trial for this machine, and `license-manager status` showed `Trial-Type: Verified`,
`Status: Expired`, `Has-Trial: No` (#383). Posit's own image of Connect 2026.11 needs a
licence key or file, and so does Workbench 2026.11. So the install never starts a trial:
the pack sets `RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1` for the install of the package,
as Posit's image does (`deploy.host.install_environment`).

**A pack without a licence** runs. Connect answers `/__ping__`, and 402 on every other
page. The step install prints the status of the licence manager, and the Overview shows the
pack as "Needs a licence" with those lines, the link to the trial licence, and "Give a
licence". It is not a failure: no incident, no restart, no rollback.

**A licence given later** goes to the same machine: the core writes it into the parameters
of the host, and the work item "Apply the new inputs" runs the step `licence` of 50-app on
the machine that runs now. It never makes a new machine: a new machine would be a second
computer for the trial terms.

**The trial terms** of Posit's end user licence agreement (section 2) apply to a trial
licence:

- Use the trial only to decide whether to buy Connect.
- Run one copy, on one computer.
- Never make a new machine to use a trial again, and stop at the end of the trial.

At the end of a trial Connect answers 402 again: give the licence that you bought with "Give
a new licence" on the Overview, or remove the pack. The core does not see the end of a
trial yet; the dashboard keeps showing the licence that was given.

## The steps on the machine

The steps of the core run as root through Run Command (`docs/PACKS.md` E.6 and E.12).

The step `install`:

1. It mounts the data volume at `/var/lib/rstudio-connect`.
2. It lets only root reach the instance metadata address.
3. It writes the environment file of the unit with `CONNECT_POSTGRES_PASSWORD`, and
   `host/connect.gcfg` as `/etc/rstudio-connect/rstudio-connect.gcfg` (mode 0600).
4. It installs R and Quarto, then Connect, with
   `RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1`, and holds each package. The package of
   Connect copies its default configuration only when the file is not there, and enables the
   unit. With the variable its `postinst` skips `license-manager initialize` and does not
   start the unit; the step starts it.
5. It waits for `/__ping__` on `127.0.0.1:3939` and checks that `rstudio-connect` is
   `2026.11.1-1`.
6. It prints `/opt/rstudio-connect/bin/license-manager status` between the lines
   `--- licence status of connect-vm` and `--- end of the licence status of connect-vm`. A
   line whose name has `key` shows only its name, because the output of a step is in the
   command history of the account.
7. It runs `host/after-start.sh`.

A package that a step installed before from the same SHA-256 stays as it is, so a machine
whose Connect was installed before this version keeps the licence state of that install.

The step `licence` runs after the step `install` when the core gives a new revision of the
inputs of the pack:

1. It reads the inputs from the parameters below `/clanker-host/<env>/connect-vm/inputs/`.
2. It stops Connect. A licence file goes to `/var/lib/rstudio-connect/connect-vm.lic` (root,
   mode 0600, in one rename); Connect reads a `.lic` file there before any other licence.
   A licence key, when no file is given, goes to `license-manager activate`, and the file of
   an earlier licence is removed. While Connect is stopped, no content sees the key on the
   command line of the licence manager.
3. It starts Connect, waits for `/__ping__`, and fails when
   `/__api__/v1/server_settings/public` answers 402: Connect did not take the licence.
4. It prints the status of the licence manager, and runs the hook with the password of the
   first administrator.

No output and no log of a step holds the key, a line of the file or a password.

The hook makes the first user of Connect, the administrator `admin`, with the generated
input `admin-password`, only in the step `licence` and only when Connect answers with a
valid licence. While Connect has no user, `POST /__api__/v1/users` makes the first user
without an API key for anyone who reaches it; the port of the machine is not open to the
network, and the hook asks on the loopback address. `clanker password --pack connect-vm`
and "Show the sign-in" of the Overview show the password.

## What the pack installs

The record `releases/2026.11.1.json` pins each package by its URL and SHA-256, from the
`Packages` index of Posit's signed apt repositories. Their `InRelease` files have a good
signature of Posit's key `51C0B5BB19F92D60`.

| Package | Repository | Installs to |
|---|---|---|
| `rstudio-connect` 2026.11.1 (Debian version `2026.11.1-1`) | `https://dl.posit.co/public/pro` | `/opt/rstudio-connect`, the unit `rstudio-connect.service` |
| `r-4.6.2` (runtime `r`) | `https://dl.posit.co/public/open` | `/opt/R/4.6.2` |
| `quarto` 1.11.9 (runtime `quarto`) | `https://dl.posit.co/public/open` | `/opt/quarto`. A later Quarto replaces it: the package has one name for every version |

Each has an arm64 and an amd64 file. The step uses the architecture of the machine. The
default type is `r7g.large` (arm64, 2 vCPU, 16 GiB), about 20.40 USD a week with its
volumes. The data volume holds `/var/lib/rstudio-connect`, the data directory of Connect,
and has 100 GiB.

Python is off: Posit no longer builds Python. A later release adds it with `uv`.

The configuration file sets:

- the PostgreSQL URL of the database and role `connect-vm`, without the password;
- the data directory;
- no self-registration: only the hook makes the first user;
- R 4.6.2 and Quarto 1.11.9, with no scan for other R versions;
- Python off;
- the package repository of Posit for Ubuntu 24.04;
- the service log to the journal and the access log to a file.

`Server.Address` stays empty until the route exists. Until then the journal of Connect has
the line "MCPB materialization failed: parse Server.Address: server address cannot be
empty".

## Health and version

| Check | Path | Why |
|---|---|---|
| `ping` | `/__ping__` | It answers also without a valid licence. The step waits for it on the host |
| `settings` (primary) | `/__api__/v1/server_settings/public` | It reads the database. It answers 402 without a valid licence |

The version is the version output of the layer (`app_version` `layer`). The step checks the
installed version before the apply ends. The checks go through the route. Until the route
exists, the check after an apply passes on the version output, which the step checked on
the host, and the monitor takes no sample of the pack.

## Upgrade

Connect migrates its database at each start, and Posit does not support a downgrade. Each
record says `schema_change: true`, so a failed upgrade goes to a person. The dump and the
snapshot before an upgrade are not built yet (`docs/PACKS.md` E.7): do not upgrade this
pack yet.
