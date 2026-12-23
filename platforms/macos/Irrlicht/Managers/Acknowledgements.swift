import AppKit

/// The licence notices of the third-party code compiled into Irrlicht.
/// `tools/build-release.sh` copies the file into the app bundle.
enum Acknowledgements {
    /// Nil in SwiftPM dev and test builds, which have no app bundle to carry it.
    static func fileURL(in bundle: Bundle = .main) -> URL? {
        bundle.url(forResource: "THIRD_PARTY_NOTICES", withExtension: "md")
    }

    /// Opens the file in the user's text editor, or shows it in Finder when no
    /// app on this Mac opens Markdown files.
    static func open(_ url: URL) {
        if !NSWorkspace.shared.open(url) {
            NSWorkspace.shared.activateFileViewerSelecting([url])
        }
    }
}
