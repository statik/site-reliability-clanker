import AppKit
import Network
import WebKit

/// The dialog that asks where the control plane on Google Cloud is.
enum TunnelForm {
    /// Shows the settings and returns the changed ones, or nil when the person cancels.
    @MainActor
    static func ask(_ current: TunnelSettings) -> TunnelSettings? {
        let alert = NSAlert()
        alert.messageText = "Open the dashboard through the tunnel"
        alert.informativeText = "S.R.C. finds the core on Google Cloud, opens an IAP tunnel to "
            + "its relay port and shows the dashboard in a window of its own. Only that window "
            + "uses the tunnel. You need a Google Cloud sign-in (clanker gcp login, or the "
            + "application-default credentials of gcloud) and the role "
            + "roles/iap.tunnelResourceAccessor."
        let fields = [
            ("Project", current.project), ("Zone", current.zone),
            ("Instance group of the core", current.group),
            ("Name of the dashboard", current.dashboard), ("Name of Keycloak", current.keycloak),
        ].map { label, value -> (NSTextField, NSTextField) in
            let field = NSTextField(string: value)
            field.widthAnchor.constraint(equalToConstant: 300).isActive = true
            return (NSTextField(labelWithString: label + ":"), field)
        }
        let grid = NSGridView(views: fields.map { [$0.0, $0.1] })
        grid.rowSpacing = 8
        grid.column(at: 0).xPlacement = .trailing
        grid.frame = NSRect(origin: .zero, size: grid.fittingSize)
        alert.accessoryView = grid
        alert.addButton(withTitle: "Open")
        alert.addButton(withTitle: "Cancel")
        alert.window.initialFirstResponder = fields.first?.1
        guard alert.runModal() == .alertFirstButtonReturn else { return nil }
        let values = fields.map { $0.1.stringValue }
        return TunnelSettings(
            project: values[0], zone: values[1], group: values[2], dashboard: values[3],
            keycloak: values[4]
        ).trimmed()
    }
}

/// The website data store of the window of the tunnel. It is apart from the store of the
/// other windows, and it keeps the sign-in between two tunnels. Its proxy is the CONNECT
/// proxy of `clanker tunnel` on 127.0.0.1, so only this window's traffic goes through the
/// tunnel.
@available(macOS 14.0, *)
enum TunnelStore {
    private static let identifier = UUID(uuidString: "3B0F8E52-6C1D-4B7A-9E43-2A5D7C81F0B6")!

    @MainActor
    static func dataStore() -> WKWebsiteDataStore {
        WKWebsiteDataStore(forIdentifier: identifier)
    }

    /// The HTTP CONNECT proxy at the address that `clanker tunnel` printed.
    static func proxy(_ address: URL) -> ProxyConfiguration? {
        guard let host = address.host, let number = address.port,
              let port = UInt16(exactly: number).flatMap(NWEndpoint.Port.init(rawValue:))
        else { return nil }
        return ProxyConfiguration(httpCONNECTProxy: .hostPort(host: .init(host), port: port))
    }
}
