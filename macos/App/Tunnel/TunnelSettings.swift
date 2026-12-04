import Foundation

/// The control plane on Google Cloud that the app reaches through `clanker tunnel`: where
/// the tunnel finds the core, and the two names that the window of the tunnel shows. The
/// app keeps the last settings in its defaults.
struct TunnelSettings: Codable, Equatable {
    var project = ""
    var zone = ""
    /// The managed instance group of the core, or the name of its instance.
    var group = ""
    /// The host name of the dashboard, such as src-prod.example.com.
    var dashboard = ""
    /// The host name of Keycloak, such as src-prod-idp.example.com.
    var keycloak = ""

    static let defaultsKey = "tunnel"

    /// The arguments of `clanker tunnel`.
    var arguments: [String] {
        [
            "tunnel", "--cloud", "gcp", "--project", project, "--zone", zone, "--group", group,
            "--dashboard", dashboard, "--keycloak", keycloak,
        ]
    }

    /// The names that stay in the window of the tunnel. Other addresses open in the browser.
    var hosts: Set<String> { [dashboard.lowercased(), keycloak.lowercased()] }

    var dashboardURL: URL? { URL(string: "https://\(dashboard)/") }

    /// The settings without spaces around the values.
    func trimmed() -> TunnelSettings {
        let clean = { (text: String) in text.trimmingCharacters(in: .whitespacesAndNewlines) }
        return TunnelSettings(
            project: clean(project), zone: clean(zone), group: clean(group),
            dashboard: clean(dashboard), keycloak: clean(keycloak)
        )
    }

    /// What is wrong with the settings, or nil when `clanker tunnel` can start with them.
    var problem: String? {
        let fields = [("project", project), ("zone", zone), ("group", group)]
        if let empty = fields.first(where: { $0.1.isEmpty }) {
            return "The \(empty.0) is empty."
        }
        for (label, host) in [("dashboard", dashboard), ("Keycloak", keycloak)]
            where !TunnelSettings.isHostName(host)
        {
            return "The name of the \(label) must be a host name such as src-prod.example.com, "
                + "not \"\(host)\"."
        }
        return nil
    }

    /// A name such as src-prod.example.com: labels of letters, digits and hyphens, with a dot
    /// between them. No scheme, no port and no path.
    static func isHostName(_ text: String) -> Bool {
        let label = "[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?"
        return text.range(of: "^\(label)(\\.\(label))+$", options: .regularExpression) != nil
    }

    /// Finds the address of the proxy in the output of `clanker tunnel`, which prints it on a
    /// line that starts with `tunnelProxyLine` of cmd/clanker/tunnel.go.
    static func proxyAddress(in text: String) -> URL? {
        let pattern = #"The proxy of the tunnel listens on http://127\.0\.0\.1:[0-9]{1,5}\b"#
        guard let range = text.range(of: pattern, options: .regularExpression) else {
            return nil
        }
        let address = text[range].replacingOccurrences(
            of: "The proxy of the tunnel listens on ", with: ""
        )
        guard let url = URL(string: address), let port = url.port, port > 0, port <= 65535 else {
            return nil
        }
        return url
    }

    static func saved(in defaults: UserDefaults = .standard) -> TunnelSettings {
        guard let data = defaults.data(forKey: defaultsKey),
              let settings = try? JSONDecoder().decode(TunnelSettings.self, from: data)
        else { return TunnelSettings() }
        return settings
    }

    func save(in defaults: UserDefaults = .standard) {
        // Five strings always encode.
        if let data = try? JSONEncoder().encode(self) {
            defaults.set(data, forKey: TunnelSettings.defaultsKey)
        }
    }
}
