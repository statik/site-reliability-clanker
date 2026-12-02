import AppKit
import Sparkle

/// Owns Sparkle, which finds and installs a new release of the app.
///
/// Sparkle starts only in a release: a copy with the Developer ID signature of the release
/// team (`SigningCheck`) and a public key for the signatures of the updates in Info.plist.
/// Any other copy cannot install what the feed offers, so it has no controller, and the menu
/// item Check for Updates… says how to get a release instead.
///
/// Info.plist has the settings: the feed `SUFeedURL`, the key `SUPublicEDKey`, a check in the
/// background once a day (`SUEnableAutomaticChecks`), no install without a question
/// (`SUAutomaticallyUpdate`), and no system profile (`SUEnableSystemProfiling`).
@MainActor
final class Updater {
    /// The key of Info.plist that holds the public EdDSA key of the updates.
    static let publicKeyKey = "SUPublicEDKey"

    /// Where a person downloads the newest release by hand.
    static let releasesPage = URL(
        string: "https://github.com/statik/site-reliability-clanker/releases/latest")!

    /// Sparkle's controller, or nil when this copy cannot install updates.
    let controller: SPUStandardUpdaterController?

    /// Sparkle's delegate. Sparkle holds its delegate weakly, so this property keeps it.
    let watcher = UpdateWatcher()

    /// - Parameter enabled: Whether to start Sparkle. Tests give false: true starts a real
    ///   updater that asks the real feed.
    init(enabled: Bool) {
        controller = enabled
            ? SPUStandardUpdaterController(
                startingUpdater: true, updaterDelegate: watcher, userDriverDelegate: nil)
            : nil
    }

    /// Starts Sparkle when the running app is a release that can update itself.
    convenience init() {
        self.init(enabled: Updater.canUpdate(Bundle.main))
    }

    /// True when the bundle can install a release: it has a valid public key and the
    /// Developer ID signature of the team that its Info.plist names.
    static func canUpdate(_ bundle: Bundle) -> Bool {
        isPublicKey(bundle.object(forInfoDictionaryKey: publicKeyKey) as? String)
            && SigningCheck.isDeveloperIDSigned(
                bundleURL: bundle.bundleURL, team: SigningCheck.releaseTeam(of: bundle))
    }

    /// True for a public EdDSA key as `generate_keys` of Sparkle prints it: 32 bytes in
    /// base64. The placeholder in `macos/Info.plist` is not one, so a build with it keeps
    /// Sparkle off, and Sparkle never shows its alert about a missing key.
    static func isPublicKey(_ text: String?) -> Bool {
        guard let text, let data = Data(base64Encoded: text) else { return false }
        return data.count == 32
    }

    /// Whether this copy can update itself.
    var available: Bool { controller != nil }

    /// Whether a check can start now: updates are on and no check runs.
    var canCheck: Bool { controller?.updater.canCheckForUpdates ?? false }

    /// Asks the feed now. Sparkle shows the answer in its own window.
    func checkForUpdates() {
        controller?.checkForUpdates(nil)
    }
}

/// Sparkle's delegate. It holds the quit for an update back while the app must not quit, for
/// example during a reset of the demo environment, which a quit would leave half done.
@MainActor
final class UpdateWatcher: NSObject, SPUUpdaterDelegate {
    /// True while the app must not quit.
    var busy: () -> Bool = { false }

    /// The install of an update that waits until the app may quit.
    private var waiting: (() -> Void)?

    /// Whether an update waits until the app may quit.
    var isWaiting: Bool { waiting != nil }

    func updater(
        _: SPUUpdater, shouldPostponeRelaunchForUpdate _: SUAppcastItem,
        untilInvokingBlock installHandler: @escaping () -> Void
    ) -> Bool {
        postpone(installHandler)
    }

    /// Keeps the install for later when the app is busy, and says whether it did.
    func postpone(_ install: @escaping () -> Void) -> Bool {
        guard busy() else { return false }
        waiting = install
        return true
    }

    /// Lets an update that waits quit the app and install itself. The quit stops the
    /// program `clanker` like every other quit.
    func resume() {
        let install = waiting
        waiting = nil
        install?()
    }
}
