# The macOS app and its disk image

`make dmg VERSION=v0.2.0` writes `dist/SRC.dmg`. The image has the app
`Site Reliability Clanker.app` for Apple silicon and for Intel, and a link to the
Applications folder.

## What the app is

The app is a small window around the `clanker` program.

- `Contents/MacOS/SRC` is the Swift program that macOS starts. The source is in
  `macos/App`.
- `Contents/MacOS/clanker` is the same program as `dist/clanker-darwin-*`, for both
  processor types.
- `Contents/MacOS/tofu` is the release of OpenTofu that `internal/tofu/opentofu.sums` pins,
  for both processor types. The installer on AWS runs it, so a person needs no OpenTofu of
  their own. `Contents/Resources/OpenTofu` has its licence (Mozilla Public License 2.0) and
  a notice with the address of its source code.
- When the app starts, it runs `clanker setup --app` and shows the wizard in its window.
  The dashboard opens in a second window.
- When the setup is finished, a later start of the app starts the control plane and shows
  the dashboard. The wizard does not start again.
- The menu item **Check for Updates…** of the S.R.C. menu asks for a newer release (see
  "Updates" below).
- The menu item **Settings…** of the S.R.C. menu (Command-comma) shows the page Settings of
  the dashboard (`/settings`): the provider of the language model, and Start and Stop for
  the local inference. The app asks the wizard where the control plane runs. For a control
  plane on this machine, the page is in the window that shows the dashboard, or in a new
  window when no window shows the dashboard. For an installation on AWS, the page Settings
  of the dashboard in AWS opens in the default browser. Before that installation ends, an
  alert says that no control plane runs yet.
- The app gives the program a search path with the login shell path and the usual install
  directories (`/opt/homebrew/bin`, `/usr/local/bin`, `~/.docker/bin`). An app that Finder
  starts gets only the system directories, and then the wizard does not find `docker`.
- A closed window does not stop the control plane. A click on the Dock icon shows the
  window again. Quit (Command-Q) stops the program and the tools that it started.
- The output of the program is in `~/Library/Logs/Site Reliability Clanker/clanker.log`.
- The data directory is `~/.clanker`, the same as for the downloaded binary.

## A test image

With no settings, the script signs the app ad hoc and does not notarize it:

```sh
make dmg VERSION=v0.2.0
```

This image opens on the Mac that built it. Gatekeeper refuses it on other Macs. Do not
publish it.

The app of a test image has the entitlement `com.apple.security.cs.disable-library-validation`.
The hardened runtime loads only a framework of the same team, an ad hoc signature has no
team, and without the entitlement the app cannot load Sparkle and does not start. A signed
image never has the entitlement: the script fails when the signature of Xcode has it.

## Updates

The app embeds [Sparkle](https://sparkle-project.org) 2.10.1, as the sibling project zag
does. `scripts/macos/sparkle-tools.sh` downloads the release of Sparkle, checks its pinned
SHA-256 and puts the framework and the tools into `build/macos/sparkle`. `package.sh` runs
it.

- Sparkle starts only in a copy that can install a release: a valid Developer ID signature
  of the team in `SIGNING_TEAM`, and a public key in `SUPublicEDKey` of `macos/Info.plist`.
  `package.sh` writes `SIGNING_TEAM` into the key `SRCSigningTeam` of the Info.plist of the
  app, so the team ID is not in this repository. In any other copy, Check for Updates…
  says that the copy does not update itself and opens the releases page.
- The feed is the asset `appcast.xml` of the newest release:
  `https://github.com/statik/site-reliability-clanker/releases/latest/download/appcast.xml`.
  GitHub answers with two redirects (to `releases/download/<tag>/appcast.xml`, then to
  `release-assets.githubusercontent.com`), all HTTPS. The downloader of Sparkle 2.10.1
  (`Downloader/SPUDownloader.m`) has no handler for redirects, so the URL session follows
  them. No extra repository and no Pages site holds the feed. The newest release must be a
  version: a release such as `site-video` must not be marked as the latest, or the feed
  answers 404 and no copy finds an update.
- Sparkle looks for an update once a day in the background (`SUEnableAutomaticChecks`). It
  installs nothing without a question (`SUAutomaticallyUpdate` is false). It sends no
  system profile (`SUEnableSystemProfiling` is false): its requests carry only the
  User-Agent of the app and of Sparkle. It checks the EdDSA signature of each archive before
  it unpacks it (`SUVerifyUpdateBeforeExtraction`).
- When Sparkle quits the app to install an update, the app stops `clanker setup` as with
  each quit. During **Reset Demo Environment** the install waits until the reset ends.
- `make macos-test` runs the unit tests of the updater and of the signature check
  (`macos/Package.swift`, `macos/Tests`). They need Xcode.

### The key of the updates (one time)

Sparkle accepts an update only with the EdDSA signature of the key of the release. The
private key stays in the login keychain of the Mac that makes the releases. It is never in
this repository, in an environment variable or in a log.

1. Get the tools: `scripts/macos/sparkle-tools.sh`.
2. Make the key in the login keychain. The command prints the public key:

   ```sh
   build/macos/sparkle/bin/generate_keys --account site-reliability-clanker
   ```

3. Put the public key into `SUPublicEDKey` of `macos/Info.plist`, and merge that change.
   The public key is not a secret. The key of the releases was made on 2026-12-09.
4. Keep a copy of the private key in a safe place outside the repository, such as a
   password manager. With the key lost, no installed copy accepts a new update, and each
   person must download the app again:

   ```sh
   build/macos/sparkle/bin/generate_keys --account site-reliability-clanker -x <file>
   ```

   On another release Mac, import it with `generate_keys --account site-reliability-clanker
   -f <file>`, then remove the file.

A signed and notarized build fails while `SUPublicEDKey` is not a key.

## A signed and notarized image

### One-time setup

You need a membership in the Apple Developer Program, and Xcode in `/Applications`.

No certificate and no private key are on the build machine. Xcode asks Apple to sign with
the Developer ID certificate that Apple keeps for the team (a cloud-managed certificate).

1. Sign in to Xcode: Settings, Accounts, the plus button. The account must have the right
   to use cloud-managed Developer ID certificates in the team. The Account Holder has it
   and can give it to other members.
2. Create an app-specific password for your Apple Account at
   <https://account.apple.com>, in Sign-In and Security.
3. Store the sign-in for the notary service in the keychain. The command asks for the
   Apple Account, the team ID and the app-specific password. The name of the profile is
   your choice:

   ```sh
   xcrun notarytool store-credentials src-notary
   ```

The team of Xcode and the team of the notary sign-in must be the same. Do not put the team
ID or the Apple Account in this repository.

### Each release

```sh
export SIGNING_TEAM="<team ID>"
export NOTARY_PROFILE="src-notary"
make dmg VERSION=v0.2.0
```

These commands alone build a signed image without the images of the release: its installer
on AWS builds from a checkout. A release that people download is made with the steps of
"A release with images" below.

The script `scripts/macos/package.sh` then does these steps:

1. It builds the app with Sparkle in `Contents/Frameworks`, without the XPC services of
   Sparkle, which only a sandboxed app uses. `go run ./scripts/macos/opentofu` downloads the
   zip of the pinned OpenTofu for each processor type, and refuses a zip whose SHA-256 is
   not the one of the pin; `lipo` joins the two programs into `Contents/MacOS/tofu`. It
   signs the code inside the app and then the app, ad hoc and with the hardened runtime.
2. It puts the app into an Xcode archive and lets `xcodebuild -exportArchive` sign it with
   the Developer ID method. It checks that the app, `clanker`, `tofu`, `Sparkle.framework`, and
   `Autoupdate` and `Updater.app` of Sparkle have the Developer ID authority, the team, the
   hardened runtime and a secure timestamp, and that the app does not turn the library
   validation off.
3. It sends the app to the notary service, waits, and staples the ticket to the app.
4. It builds the image with `dmgbuild` (the version and the hashes are in
   `scripts/macos/dmg/requirements.txt`).
5. It sends the image to the notary service and staples the ticket. The image has no
   signature of its own, because no private key is on the machine. The ticket is enough
   for Gatekeeper.
6. It validates the two tickets, copies the app out of the image, and asks Gatekeeper to
   accept the copy (`spctl`).

With `SIGNING_TEAM` only, the script signs and does not notarize. Use this to test the
sign-in of Xcode. Do not publish that image.

The first notarization of a team can take much longer than the later ones.

`make publish` (step 4 of "A release with images" below) writes the appcast of the release
with `scripts/macos/appcast.sh`, on the same Mac, in your login session. The script signs
the image with the key of the updates in the login keychain, as `release-app.sh` of zag does,
and checks that the key is the key in `macos/Info.plist`. The tag must be a release such as
`v0.2.0`. `make publish` then uploads `dist/SRC.dmg` and `dist/appcast.xml` to the release
with these names. The names have no version, so this address always gives the newest image:

```text
https://github.com/statik/site-reliability-clanker/releases/latest/download/SRC.dmg
```

`dist/checksums.txt` has the checksum of the image.

### A check as a person who downloads

Download the image with a browser, so that it has the quarantine mark. Then:

```sh
xcrun stapler validate SRC.dmg
```

Open the image, move the app to Applications, and open the app with a double-click.

## A release with images

The owner builds each release on the release Mac with `make`. The app and the released
`clanker` then install and upgrade on AWS with the images of their own release, with no
Docker, no `ops` and no checkout on the machine of the person.

### One-time setup for a release with images

1. The setups of "A signed and notarized image" and of "The key of the updates" above. A
   notarized build fails while `macos/Info.plist` has no public key of the updates.
2. Docker with buildx, `jq`, `gh` signed in to the repository, Go, Node 22, `pnpm`, and
   `ops` from <https://ops.city> for the disk image of the core. `make` finds `ops` in `PATH`
   or in `~/.ops/bin`; `OPS=<path>` names another.
3. A token for the registry: a classic personal access token with the scope
   `write:packages` only. Keep it in the keychain or in a password manager, not in a file of
   the checkout.

### The steps of a release

1. Tag the commit and push the tag. The checkout must have no change that is not committed.

   ```sh
   git tag -a v0.5.0 -m v0.5.0
   git push origin v0.5.0
   ```

2. Push the images. `make release-images` checks that `HEAD` has the tag and that nothing
   is changed, runs `make bundle`, and runs `scripts/release/push-images.sh`. The script
   builds with the local Docker buildx for linux/arm64 the runner image
   (`build/runner/Dockerfile`, with the binary of the release in it) and the images of each
   application pack with a build program (`apps/paperboat/build.sh`). It pushes them to
   `ghcr.io/statik/site-reliability-clanker/runner:<tag>` and
   `ghcr.io/statik/site-reliability-clanker/<pack>:<version of the application>`, reads the
   digest of each image from the registry after the push, and writes them to
   `dist/images.json`.

   ```sh
   docker login ghcr.io --username <GitHub user>   # the token as the password
   make release-images VERSION=v0.5.0
   docker logout ghcr.io
   ```

3. Build the binaries and the app.

   ```sh
   export SIGNING_TEAM="<team ID>"
   export NOTARY_PROFILE="src-notary"
   make dmg VERSION=v0.5.0 RELEASE_IMAGES=dist/images.json
   ```

   `make release` builds `dist/clanker-linux-arm64` first, without a manifest: it is the
   binary of the core. `scripts/release/coreimage` then builds two disk images of the
   core from it with `ops build`, the Nanos kernel that the release pins (`release.Nanos` in
   `internal/release/manifest.go`) and the configuration of `setup.ReleaseImageConfig`. For
   AWS (`-cloud aws`) it has the arguments of the core with `--instance-settings`, the Amazon
   DNS server and UEFI. For Google Cloud (`-cloud gcp`) it has `--cloud gcp`, the metadata
   server of Compute Engine as DNS server and UEFI. The images hold no setting of an
   installation. `ops` keeps the kernel that it downloads and the images in
   `build/core-image/.ops` (`OPS_HOME`), not in `~/.ops`. The tool compresses the image for
   AWS into `dist/clanker-core-arm64.img.gz`. It puts the image for Google Cloud, padded
   with zeros to whole GiB, as `disk.raw` into the gzip-compressed tar file
   `dist/clanker-core-gcp-arm64.tar.gz`, the form that Compute Engine imports. `make
   release` then builds an x86-64 binary of the core without a manifest,
   `build/core-image/clanker-linux-amd64-core`, and the tool makes a third disk image from
   it with `-cloud gcp -arch amd64`: `dist/clanker-core-gcp-amd64.tar.gz`, which boots
   without UEFI and asks for virtio-net. The installer on Google Cloud uses that one: the
   gVNIC driver of Nanos 0.1.55 has no network on Arm instances (nanovms/nanos#2209). For
   each image it writes the SHA-256, the size, the size of the disk and the kernel into
   `build/core-image/aws.json`, `build/core-image/gcp.json` and
   `build/core-image/gcp-amd64.json`. `scripts/release/manifest`
   then writes `internal/release/release.json` with the version, the commit, each image by
   its repository, tag and digest, the SHA-256 of `dist/clanker-linux-arm64` and the three
   disk images; it refuses a version that is not a tag, an image without a digest and a disk
   image without its checksum, sizes and kernel. `make release` builds
   `clanker-darwin-arm64`, `clanker-darwin-amd64` and `clanker-linux-amd64` with the build
   tag `release`, which embeds that manifest, and writes
   `dist/release.json` (the manifest with the SHA-256 of all four binaries) and
   `dist/checksums.txt`. `scripts/macos/package.sh` signs and notarizes the app with the two
   darwin binaries, as above.

4. Publish.

   ```sh
   make publish VERSION=v0.5.0
   ```

   `scripts/release/publish.sh` checks that `dist/release.json` is the manifest of the tag,
   that each binary in `dist` has its SHA-256 and that `dist/clanker-core-arm64.img.gz`,
   `dist/clanker-core-gcp-arm64.tar.gz` and `dist/clanker-core-gcp-amd64.tar.gz` have their
   SHA-256 and their size, so that a later
   build without `RELEASE_IMAGES` cannot slip in.
   For a tag vX.Y.Z it runs `scripts/macos/appcast.sh`, which writes `dist/appcast.xml` for
   the update function of the app. It creates the release as a
   draft with `gh`, uploads the four binaries, `clanker-core-arm64.img.gz`,
   `clanker-core-gcp-arm64.tar.gz`, `clanker-core-gcp-amd64.tar.gz`, `checksums.txt`, `release.json`, `SRC.dmg` and
   `appcast.xml`, and then publishes it, so that
   `releases/latest` never names a release without its assets. A tag with a suffix, such as
   v0.5.0-rc.1, becomes a prerelease without an appcast. A second run for the same tag
   replaces the assets.

5. After the first release only: on <https://github.com/statik?tab=packages>, open the
   packages `site-reliability-clanker/runner` and `site-reliability-clanker/paperboat`,
   Package settings, Change visibility, Public. A package is private when it is first pushed,
   and the installer reads the registry without a sign-in. Connect each package to this
   repository (Package settings, Connect repository) so that it shows on the page of the
   repository.

The installer of a release build trusts only what the program carries: it copies each image
by the digest of the manifest and checks the digest in the account after the copy. It
streams `clanker-core-arm64.img.gz` into an EBS snapshot with the AWS SDK and completes the
snapshot only when the download has the SHA-256 and the size of the manifest; otherwise it
deletes the snapshot. With another Nanos kernel, a development choice, it checks the SHA-256
of the downloaded `clanker-linux-arm64` and makes the image with `ops`. A tag of the
registry can change; the digest cannot.

`make release` without `RELEASE_IMAGES` builds the same binaries without a manifest and reads
no registry, so it works without network access to ghcr.io. Such a binary builds the images
on AWS from a checkout. `clanker-linux-arm64` never carries a manifest, so on a Linux arm64
machine the installer always builds from a checkout.

None of these steps has run for a real release yet. `make release` with a test file of
images, `make publish` with a stand-in for `gh`, and the installer of a release build against
registries in memory ran on 2026-12-02. `make release-images` did not run: it pushes to the
real registry. On 2026-12-02 `make release` with a test file of images ran
`scripts/release/coreimage` with `ops` 0.1.47 and Nanos 0.1.55 (a disk of 120 MiB, 22 MB
compressed, with an EFI system partition), put its SHA-256 into the manifest of the darwin
and linux-amd64 binaries and not into `clanker-linux-arm64`, and `scripts/release/publish.sh`
uploaded the asset to a stand-in for `gh`. QEMU booted such a disk with the UEFI firmware
of EDK2 on the machine `virt` with GICv3, without acceleration; the core read its user data
from a stand-in of
IMDSv2 and stopped at Parameter Store, which the stand-in does not serve. The upload into
EBS ran against a stand-in of EBS and EC2 only.

## Limits

- After a forced quit of the app, the `clanker` program sees that the app is gone and
  stops by itself in some seconds. The next start of the app also ends a program that an
  earlier start left.
- To remove the local environment and start again, choose **Reset Demo Environment** in
  the S.R.C. menu. The app asks for a confirmation, runs `clanker reset` and shows the
  wizard from its first step. The reset removes the local cluster, the database of the
  control plane and the saved setup with the key of the model.
- Only a release with the key of the updates updates itself. v0.4.0 and older have no
  updater: download the next release once by hand.
- The signed path with Sparkle inside was not run: it needs the sign-in of Xcode of the
  team and the notary service. `codesign --verify --deep --strict` and a start of the app
  with Sparkle loaded ran on a test image only. The same is true for `Contents/MacOS/tofu`:
  its Developer ID signature and its notarization did not run. On a test image it passed
  `codesign --verify --deep --strict` and `tofu version` printed the pinned release.
