// swift-tools-version:6.0
// The unit tests of the macOS app: `make macos-test`. scripts/macos/package.sh builds the app
// itself with swiftc; this package compiles only the files that the tests need, against the
// Sparkle that scripts/macos/sparkle-tools.sh puts into build/macos/sparkle.
import PackageDescription

let package = Package(
    name: "SRCApp",
    platforms: [.macOS(.v13)],
    targets: [
        .binaryTarget(name: "Sparkle", path: "../build/macos/sparkle/Sparkle.xcframework"),
        .target(
            name: "Updates", dependencies: ["Sparkle"], path: "App/Updates",
            // The same language mode as the build of the app in package.sh.
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        .target(
            name: "Wizard", path: "App/Wizard", swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        .target(
            name: "Tunnel", path: "App/Tunnel", swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        .testTarget(
            name: "AppTests", dependencies: ["Updates", "Wizard", "Tunnel"], path: "Tests"
        ),
    ]
)
