import Foundation
import Testing

@testable import Wizard

/// Where the menu item Settings… leads, from the state of the wizard.
struct SettingsPageTests {
    private let local = URL(string: "http://127.0.0.1:7070")!

    private func page(_ json: String) throws -> SettingsPage {
        try SettingsPage.from(state: Data(json.utf8), local: local)
    }

    @Test func aLocalInstallShowsTheDashboardOnThisMachine() throws {
        let state = #"{"state": {"target": "local"}, "dashboard_url": "http://127.0.0.1:7070"}"#
        #expect(try page(state) == .local(URL(string: "http://127.0.0.1:7070/settings")!))
    }

    @Test func beforeATargetIsChosenTheDashboardOnThisMachineIsShown() throws {
        let state = #"{"state": {"target": ""}, "dashboard_url": "http://127.0.0.1:7070"}"#
        #expect(try page(state) == .local(URL(string: "http://127.0.0.1:7070/settings")!))
    }

    @Test func anAWSInstallOpensItsDashboardInTheBrowser() throws {
        let state = #"""
            {"state": {"target": "aws", "env": "test"},
             "dashboard_url": "https://src.test.example.internal",
             "dashboard_up": true}
            """#
        let want = URL(string: "https://src.test.example.internal/settings")!
        #expect(try page(state) == .browser(want))
        let slash = state.replacingOccurrences(of: "internal\"", with: "internal/\"")
        #expect(try page(slash) == .browser(want))
    }

    /// The wizard sends no address before the installation on AWS ends.
    @Test func anAWSInstallThatHasNotEndedHasNoControlPlane() throws {
        #expect(try page(#"{"state": {"target": "aws"}, "dashboard_url": ""}"#) == .noControlPlane)
        #expect(try page(#"{"state": {"target": "aws"}}"#) == .noControlPlane)
    }

    @Test func anAnswerWithoutTheStateIsAnError() {
        #expect(throws: DecodingError.self) { try page(#"{"error": "token is wrong"}"#) }
        #expect(throws: DecodingError.self) { try page("not json") }
    }

    @Test func theRequestCarriesTheTokenOfTheWizardInAHeader() throws {
        let wizard = URL(string: "http://127.0.0.1:7071/?token=abc123")!
        let request = try #require(SettingsPage.stateRequest(wizard: wizard))
        #expect(request.url == URL(string: "http://127.0.0.1:7071/api/state"))
        #expect(request.value(forHTTPHeaderField: "X-Setup-Token") == "abc123")
        #expect(request.httpMethod == "GET")
    }

    @Test func anAddressWithoutATokenGivesNoRequest() {
        #expect(SettingsPage.stateRequest(wizard: URL(string: "http://127.0.0.1:7071/")!) == nil)
        let empty = URL(string: "http://127.0.0.1:7071/?token=")!
        #expect(SettingsPage.stateRequest(wizard: empty) == nil)
    }

    @Test func aStatusOtherThanOKSaysWhichOne() {
        #expect(
            SettingsError.status(401).localizedDescription
                == "the wizard answered with the status 401.")
    }
}
