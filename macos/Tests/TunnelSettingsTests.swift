import Foundation
import Testing

@testable import Tunnel

/// The settings of the window of the tunnel and the output of `clanker tunnel`.
struct TunnelSettingsTests {
    private let settings = TunnelSettings(
        project: "fixture-project", zone: "us-central1-a", group: "clanker-core",
        dashboard: "src-test.example.test", keycloak: "src-test-idp.example.test"
    )

    @Test func theArgumentsAreThoseOfClankerTunnel() {
        #expect(settings.arguments == [
            "tunnel", "--cloud", "gcp", "--project", "fixture-project", "--zone",
            "us-central1-a", "--group", "clanker-core", "--dashboard", "src-test.example.test",
            "--keycloak", "src-test-idp.example.test",
        ])
        #expect(settings.dashboardURL == URL(string: "https://src-test.example.test/"))
        #expect(settings.hosts == ["src-test.example.test", "src-test-idp.example.test"])
    }

    @Test func completeSettingsHaveNoProblem() {
        #expect(settings.problem == nil)
    }

    @Test func anEmptyFieldOrAnAddressInPlaceOfANameIsAProblem() {
        var empty = settings
        empty.group = ""
        #expect(empty.problem == "The group is empty.")
        for bad in ["", "https://src.example.test", "src.example.test:443", "src", "a b.test"] {
            var wrong = settings
            wrong.keycloak = bad
            #expect(wrong.problem?.contains("Keycloak") == true, "keycloak \(bad)")
        }
    }

    @Test func trimmedRemovesSpacesAroundTheValues() {
        let spaced = TunnelSettings(
            project: " fixture-project", zone: "us-central1-a\n", group: " clanker-core ",
            dashboard: "src-test.example.test ", keycloak: "\tsrc-test-idp.example.test"
        )
        #expect(spaced.trimmed() == settings)
    }

    @Test func theProxyAddressComesFromTheLineOfClankerTunnel() {
        let output = """
            The tunnel reaches port 8443 of the core clanker-core-abcd in us-central1-a.
            The proxy of the tunnel listens on http://127.0.0.1:53124 for https://a.test only.
            """
        #expect(TunnelSettings.proxyAddress(in: output) == URL(string: "http://127.0.0.1:53124"))
        #expect(TunnelSettings.proxyAddress(in: "The tunnel reaches port 8443") == nil)
        #expect(TunnelSettings.proxyAddress(
            in: "The proxy of the tunnel listens on http://10.0.0.5:53124 for"
        ) == nil)
        #expect(TunnelSettings.proxyAddress(
            in: "The proxy of the tunnel listens on http://127.0.0.1:99999 for"
        ) == nil)
    }

    @Test func theSettingsAreKeptInTheDefaults() throws {
        let name = "TunnelSettingsTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        #expect(TunnelSettings.saved(in: defaults) == TunnelSettings())
        settings.save(in: defaults)
        #expect(TunnelSettings.saved(in: defaults) == settings)
    }
}
