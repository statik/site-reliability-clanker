import Foundation
import Testing

@testable import Updates

/// Only a disabled updater runs here. An enabled one would start Sparkle against the real
/// feed.
@MainActor
struct UpdaterTests {
    @Test func aDisabledUpdaterOffersNothing() {
        let updater = Updater(enabled: false)
        #expect(updater.available == false)
        #expect(updater.controller == nil)
        #expect(updater.canCheck == false)
        updater.checkForUpdates()
        #expect(updater.available == false)
    }

    /// The test runner is signed by Apple, not with the Developer ID of the release team,
    /// and has no public key of the updates.
    @Test func theTestRunnerCannotUpdateItself() {
        #expect(Updater.canUpdate(Bundle.main) == false)
    }

    @Test func onlyThirtyTwoBytesInBase64AreAPublicKey() {
        let key = Data(repeating: 7, count: 32).base64EncodedString()
        #expect(Updater.isPublicKey(key))
        #expect(!Updater.isPublicKey(nil))
        #expect(!Updater.isPublicKey(""))
        #expect(!Updater.isPublicKey("REPLACE_WITH_SPARKLE_PUBLIC_ED_KEY"))
        #expect(!Updater.isPublicKey(Data(repeating: 7, count: 31).base64EncodedString()))
        #expect(!Updater.isPublicKey(Data(repeating: 7, count: 64).base64EncodedString()))
    }

    /// The settings that the owner chose: the feed of the latest release, a check in the
    /// background, no install without a question, no system profile, and a check of each
    /// archive before Sparkle unpacks it.
    @Test func infoPlistHasTheSettingsOfTheUpdates() throws {
        let plist = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent()
            .appendingPathComponent("Info.plist")
        let data = try Data(contentsOf: plist)
        let info = try #require(
            try PropertyListSerialization.propertyList(from: data, format: nil)
                as? [String: Any])
        #expect(info["SUFeedURL"] as? String
            == "https://github.com/statik/site-reliability-clanker/releases/latest/download/"
            + "appcast.xml")
        #expect(info["SUEnableAutomaticChecks"] as? Bool == true)
        #expect(info["SUAutomaticallyUpdate"] as? Bool == false)
        #expect(info["SUEnableSystemProfiling"] as? Bool == false)
        #expect(info["SUVerifyUpdateBeforeExtraction"] as? Bool == true)
        #expect(info[SigningCheck.teamKey] as? String == "@SIGNING_TEAM@")
        #expect(info[Updater.publicKeyKey] is String)
    }

    // MARK: - an update during a reset

    @Test func anUpdateQuitsAtOnceWhenTheAppIsNotBusy() {
        let watcher = UpdateWatcher()
        var installs = 0
        #expect(watcher.postpone { installs += 1 } == false)
        #expect(!watcher.isWaiting)
        #expect(installs == 0)
    }

    @Test func anUpdateWaitsForTheEndOfAReset() {
        let watcher = UpdateWatcher()
        var busy = true
        watcher.busy = { busy }
        var installs = 0
        #expect(watcher.postpone { installs += 1 })
        #expect(watcher.isWaiting)
        #expect(installs == 0)
        busy = false
        watcher.resume()
        #expect(installs == 1)
        #expect(!watcher.isWaiting)
        watcher.resume()
        #expect(installs == 1)
    }
}
