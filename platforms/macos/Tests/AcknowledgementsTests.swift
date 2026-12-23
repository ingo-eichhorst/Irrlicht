import XCTest
@testable import Irrlicht

final class AcknowledgementsTests: XCTestCase {
    /// The path `tools/build-release.sh` copies the file to: Contents/Resources.
    func testFindsTheNoticesInAnAppBundle() throws {
        let bundle = try makeApp(resource: "THIRD_PARTY_NOTICES.md")
        let found = try XCTUnwrap(Acknowledgements.fileURL(in: bundle))
        XCTAssertEqual(try String(contentsOf: found, encoding: .utf8), "THIRD_PARTY_NOTICES.md")
    }

    func testAnAppBundleWithoutTheFileHasNone() throws {
        let bundle = try makeApp(resource: "LICENSE")
        XCTAssertNil(Acknowledgements.fileURL(in: bundle))
    }

    /// Settings hides the button in a build without the file, so the rendered
    /// panel of a test build has no dead button.
    func testATestBuildHasNone() {
        XCTAssertNil(Acknowledgements.fileURL())
    }

    /// A fresh app bundle holding one resource, whose content is its own name.
    /// One bundle per case: `Bundle` remembers its first look at Resources.
    private func makeApp(resource: String) throws -> Bundle {
        let app = FileManager.default.temporaryDirectory
            .appendingPathComponent("Acknowledgements-\(UUID().uuidString).app")
        addTeardownBlock { try? FileManager.default.removeItem(at: app) }
        let resources = app.appendingPathComponent("Contents/Resources")
        try FileManager.default.createDirectory(at: resources, withIntermediateDirectories: true)
        try Data(resource.utf8).write(to: resources.appendingPathComponent(resource))
        return try XCTUnwrap(Bundle(url: app))
    }
}
