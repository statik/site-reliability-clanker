import Foundation
import Security

/// Says whether an app has the Developer ID signature of the team that signs the releases.
///
/// Only such a copy can install a release, so the updater starts only then. The team ID is
/// not in the source: `scripts/macos/package.sh` writes `SIGNING_TEAM` into the key
/// `SRCSigningTeam` of Info.plist, and a build without `SIGNING_TEAM` has an empty value.
///
/// The check validates the signature of the bundle: the main program and, through
/// CodeResources, its files. It is the gate that turns the updater on, not a defence against
/// a changed copy: a copy that can defeat it can also leave out the call.
enum SigningCheck {
    /// The key of Info.plist that holds the team ID of the release signature.
    static let teamKey = "SRCSigningTeam"

    /// Marks the intermediate certificate "Developer ID Certification Authority". Without it,
    /// a development signature of the same team would pass.
    static let developerIDIntermediate = "field.1.2.840.113635.100.6.2.6"

    /// The team ID that `package.sh` wrote into the bundle, or "" when it wrote none.
    static func releaseTeam(of bundle: Bundle = .main) -> String {
        bundle.object(forInfoDictionaryKey: teamKey) as? String ?? ""
    }

    /// The code requirement for a Developer ID signature of the team, or nil when the text is
    /// not a team ID. A team ID is ten capital letters or digits, so it cannot change the
    /// meaning of the requirement.
    static func requirement(team: String) -> String? {
        guard team.range(of: "^[A-Z0-9]{10}$", options: .regularExpression) != nil else {
            return nil
        }
        return "anchor apple generic"
            + " and certificate leaf[subject.OU] = \"\(team)\""
            + " and certificate 1[\(developerIDIntermediate)] exists"
    }

    /// True when the bundle at the address has a valid Developer ID signature of the team.
    /// False for an ad hoc, development or other signature, for no signature, for a file
    /// that is not code, and for a team that is not a team ID.
    static func isDeveloperIDSigned(bundleURL: URL, team: String) -> Bool {
        guard let text = requirement(team: team) else { return false }
        var code: SecStaticCode?
        guard SecStaticCodeCreateWithPath(bundleURL as CFURL, [], &code) == errSecSuccess,
              let code
        else { return false }
        var requirement: SecRequirement?
        guard SecRequirementCreateWithString(text as CFString, [], &requirement) == errSecSuccess,
              let requirement
        else { return false }
        // The strict check refuses a bundle whose signature is valid while the code that runs
        // is not the code that was signed.
        let flags = SecCSFlags(rawValue: kSecCSStrictValidate)
        return SecStaticCodeCheckValidity(code, flags, requirement) == errSecSuccess
    }
}
