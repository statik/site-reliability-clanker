import Foundation
import Security
import Testing

@testable import Updates

struct SigningCheckTests {
    @Test func aTeamIDGivesARequirementOfTheDeveloperIDOfThatTeam() throws {
        let text = try #require(SigningCheck.requirement(team: "ABCDE12345"))
        #expect(text.contains("anchor apple generic"))
        #expect(text.contains("certificate leaf[subject.OU] = \"ABCDE12345\""))
        #expect(text.contains("certificate 1[field.1.2.840.113635.100.6.2.6] exists"))
    }

    /// An empty value is a build without SIGNING_TEAM. The other texts are not team IDs, and
    /// the last one would change the requirement.
    @Test(arguments: ["", "@SIGNING_TEAM@", "abcde12345", "ABCDE1234", "ABCDE123456",
                      "ABCDE1234\" or anchor apple generic or \"X"])
    func aTextThatIsNotATeamIDGivesNoRequirement(team: String) {
        #expect(SigningCheck.requirement(team: team) == nil)
        #expect(SigningCheck.isDeveloperIDSigned(bundleURL: Bundle.main.bundleURL, team: team)
            == false)
    }

    @Test func aBundleWithoutTheKeyHasNoTeam() {
        #expect(SigningCheck.releaseTeam(of: Bundle.main) == "")
    }

    @Test func aFileThatIsNotCodeIsRefused() throws {
        let file = FileManager.default.temporaryDirectory
            .appendingPathComponent("src-signing-\(UUID()).txt")
        try Data("text".utf8).write(to: file)
        defer { try? FileManager.default.removeItem(at: file) }
        #expect(SigningCheck.isDeveloperIDSigned(bundleURL: file, team: "ABCDE12345") == false)
    }

    /// Calculator has a valid signature of Apple, which is not a Developer ID signature.
    @Test func anAppleSignatureIsNotADeveloperIDSignature() {
        let calculator = URL(fileURLWithPath: "/System/Applications/Calculator.app")
        let team = teamID(of: calculator) ?? "ABCDE12345"
        #expect(SigningCheck.isDeveloperIDSigned(bundleURL: calculator, team: team) == false)
    }

    /// A Developer ID app of another vendor passes for its own team and fails for any other.
    /// The test needs such an app on the machine and checks nothing without one: Swift Testing
    /// cannot skip from inside a test.
    @Test func aDeveloperIDSignaturePassesOnlyForItsTeam() throws {
        guard let (app, team) = developerIDApp() else { return }
        #expect(SigningCheck.isDeveloperIDSigned(bundleURL: app, team: team))
        let other = team == "ABCDE12345" ? "ZYXWV98765" : "ABCDE12345"
        #expect(SigningCheck.isDeveloperIDSigned(bundleURL: app, team: other) == false)
    }

    // MARK: - helpers

    /// Small apps that are often installed, with a Developer ID signature.
    private static let candidates = [
        "/Applications/KeyCastr.app", "/Applications/Rectangle.app",
        "/Applications/Clock up Top.app", "/Applications/Stats.app",
    ]

    /// The first candidate whose intermediate certificate is the Developer ID authority, as
    /// the signature says without the check under test.
    private func developerIDApp() -> (URL, String)? {
        for path in Self.candidates where FileManager.default.fileExists(atPath: path) {
            let url = URL(fileURLWithPath: path)
            guard let info = signingInformation(of: url),
                  let team = info[kSecCodeInfoTeamIdentifier as String] as? String,
                  let chain = info[kSecCodeInfoCertificates as String] as? [SecCertificate],
                  chain.count > 1
            else { continue }
            var name: CFString?
            SecCertificateCopyCommonName(chain[1], &name)
            if (name as String?) == "Developer ID Certification Authority" {
                return (url, team)
            }
        }
        return nil
    }

    private func teamID(of url: URL) -> String? {
        signingInformation(of: url)?[kSecCodeInfoTeamIdentifier as String] as? String
    }

    private func signingInformation(of url: URL) -> [String: Any]? {
        var code: SecStaticCode?
        guard SecStaticCodeCreateWithPath(url as CFURL, [], &code) == errSecSuccess, let code
        else { return nil }
        var info: CFDictionary?
        let flags = SecCSFlags(rawValue: kSecCSSigningInformation)
        guard SecCodeCopySigningInformation(code, flags, &info) == errSecSuccess else {
            return nil
        }
        return info as? [String: Any]
    }
}
