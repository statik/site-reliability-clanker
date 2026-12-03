import Foundation

/// Where the menu item Settings… leads. The wizard knows the target of the installation and
/// the address of its dashboard: the answer of its `GET /api/state`.
enum SettingsPage: Equatable {
    /// The page Settings of the control plane on this machine, in a window of the app.
    case local(URL)
    /// The page Settings of the control plane on AWS, in the default browser, which signs in
    /// with the identity provider of the installation.
    case browser(URL)
    /// The installation on AWS has not ended, so no control plane runs.
    case noControlPlane

    /// The request for the state of the wizard at the address that `clanker setup` printed.
    /// The wizard wants the token of that address in a header, and refuses another host.
    static func stateRequest(wizard: URL) -> URLRequest? {
        guard var parts = URLComponents(url: wizard, resolvingAgainstBaseURL: false),
              let token = parts.queryItems?.first(where: { $0.name == "token" })?.value,
              !token.isEmpty
        else { return nil }
        parts.path = "/api/state"
        parts.queryItems = nil
        guard let url = parts.url else { return nil }
        var request = URLRequest(url: url)
        request.setValue(token, forHTTPHeaderField: "X-Setup-Token")
        request.timeoutInterval = 10
        return request
    }

    /// Reads the state of the wizard. `local` is the dashboard of the control plane on this
    /// machine, for each target other than AWS.
    static func from(state data: Data, local: URL) throws -> SettingsPage {
        let state = try JSONDecoder().decode(WizardState.self, from: data)
        guard state.state.target == "aws" else {
            return .local(local.appendingPathComponent("settings"))
        }
        guard let dashboard = URL(string: state.dashboardURL), dashboard.host != nil else {
            return .noControlPlane
        }
        return .browser(dashboard.appendingPathComponent("settings"))
    }
}

/// The wizard did not answer the request for its state.
enum SettingsError: LocalizedError, Equatable {
    case status(Int)

    var errorDescription: String? {
        switch self {
        case let .status(code):
            return "the wizard answered with the status \(code)."
        }
    }
}

/// The fields of `GET /api/state` that Settings… reads.
private struct WizardState: Decodable {
    struct Saved: Decodable {
        var target = ""

        enum CodingKeys: String, CodingKey { case target }

        init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            target = try container.decodeIfPresent(String.self, forKey: .target) ?? ""
        }
    }

    var state: Saved
    var dashboardURL: String

    enum CodingKeys: String, CodingKey {
        case state
        case dashboardURL = "dashboard_url"
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        state = try container.decode(Saved.self, forKey: .state)
        dashboardURL = try container.decodeIfPresent(String.self, forKey: .dashboardURL) ?? ""
    }
}
