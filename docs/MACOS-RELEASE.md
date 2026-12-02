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
- When the app starts, it runs `clanker setup --app` and shows the wizard in its window.
  The dashboard opens in a second window.
- When the setup is finished, a later start of the app starts the control plane and shows
  the dashboard. The wizard does not start again.
- The menu item **Check for Updates…** of the S.R.C. menu asks for a newer release (see
  "Updates" below).
- The menu item **Settings…** of the S.R.C. menu (Command-comma) shows the page Settings of
  the dashboard (`/settings`): the provider of the language model, and Start and Stop for
  the local inference. The page is in the window that shows the dashboard, or in a new
  window when no window shows the dashboard.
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

3. Put the public key into `macos/Info.plist` in place of
   `REPLACE_WITH_SPARKLE_PUBLIC_ED_KEY`, and merge that change. The public key is not a
   secret.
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

The script `scripts/macos/package.sh` then does these steps:

1. It builds the app with Sparkle in `Contents/Frameworks`, without the XPC services of
   Sparkle, which only a sandboxed app uses. It signs the code inside the app and then the
   app, ad hoc and with the hardened runtime.
2. It puts the app into an Xcode archive and lets `xcodebuild -exportArchive` sign it with
   the Developer ID method. It checks that the app, `clanker`, `Sparkle.framework`, and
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

Then write the appcast of the release, on the same Mac, in your login session. The script
signs the image with the key of the updates in the login keychain, as `release-app.sh` of zag
does, and checks that the key is the key in `macos/Info.plist`. The tag must be a release
such as `v0.2.0`:

```sh
scripts/macos/appcast.sh v0.2.0 dist/SRC.dmg dist
```

Upload `dist/SRC.dmg` and `dist/appcast.xml` to the release with these names:

```sh
gh release upload v0.2.0 dist/SRC.dmg dist/appcast.xml
```

The names have no version, so this address always gives the newest image:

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
  with Sparkle loaded ran on a test image only.
