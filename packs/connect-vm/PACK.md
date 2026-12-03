# The Posit Connect VM pack

Posit Connect publishes the work of R and Python users: Shiny applications, APIs,
documents and notebooks. This pack installs Connect from Posit's Debian packages on a
machine of its own on AWS (`docs/PACKS.md` part E). `packs/connect` installs Connect on
Kubernetes instead, where it does not run without a licence.

This version installs Connect and prints the state of its licence. It has no route, no
first user and no step for a licence yet (`docs/PACKS.md` E.16, steps 6 to 9). The port of
Connect stays closed to the network.

## The licence: two modes

At the install a person chooses one of two modes. Both are equal.

| Mode | The person gives | What the install does |
|---|---|---|
| Evaluate | Nothing | It installs the package with its licence initialization, so Connect starts its automatic evaluation on this machine |
| Use a licence | A licence file (`CLANKER_PACK_CONNECT_VM_LICENSE_FILE`, the `.lic` file in base64), which Posit recommends, or a key (`CLANKER_PACK_CONNECT_VM_LICENSE_KEY`) | Not built yet: the plan of 50-app stops with a message while the pack has a value. Later the install skips the licence initialization, puts the file in place or activates the key, and only then starts Connect, so that no evaluation is used (`docs/PACKS.md` E.12) |

**Evaluate.** The trial terms of Posit's end user licence agreement apply:

- Use the evaluation only to decide whether to buy Connect.
- Run one copy, on one computer.
- Never make a new machine to start a new evaluation.

Connect counts the days of the evaluation. Posit's pages give no fixed length. At the end
Connect stops serving: give a licence, or remove the pack. The machine of the pack is never
replaced to start the evaluation again.

**Use a licence.** A file needs no network. A key needs outbound HTTPS to Posit, and it is
deactivated when the pack is removed. Until the licence step exists, a pack with a value
does not install on a host. A value that is set after an install stops every plan of
`50-app`, also the plans of the other packs, until the setting is removed again.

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

## The steps on the machine

The step `install` of the core runs as root through Run Command (`docs/PACKS.md` E.6):

1. It mounts the data volume at `/var/lib/rstudio-connect`.
2. It lets only root reach the instance metadata address.
3. It writes the environment file of the unit with `CONNECT_POSTGRES_PASSWORD`, and
   `host/connect.gcfg` as `/etc/rstudio-connect/rstudio-connect.gcfg` (mode 0600).
4. It installs R and Quarto, then Connect, and holds each package. The package of Connect
   copies its default configuration only when the file is not there, initializes the
   licence manager and starts the unit.
5. It waits for `/__ping__` on `127.0.0.1:3939` and checks that `rstudio-connect` is
   `2026.11.1-1`.
6. It runs `host/after-start.sh`.

The configuration file sets:

- the PostgreSQL URL of the database and role `connect-vm`, without the password;
- the data directory;
- R 4.6.2 and Quarto 1.11.9, with no scan for other R versions;
- Python off;
- the package repository of Posit for Ubuntu 24.04;
- the service log to the journal and the access log to a file.

`Server.Address` stays empty until the route exists.

The hook prints `license-manager status` into the output of the step. A line with a key
shows only its name, because the output of a step is in the command history of the
account. The hook does not fail on that status: the output of the first install shows
whether the evaluation started and how many days it has.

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
