import XCTest

/// Locks `SnapshotReferenceSet.directory`, which picks the reference set a
/// pinned-image suite is graded against.
///
/// Both OS arms run here on any host, because the rule is a pure function of
/// the OS version it is handed. A lock that could only be checked on the OS it
/// describes would agree with whichever host ran it (docs/swift-testing.md,
/// `PinnedScaleSnapshotTests`).
final class SnapshotReferenceSetTests: XCTestCase {
    private let testFile = "/repo/platforms/macos/Tests/SessionRowSnapshotTests.swift"
    private let base = "/repo/platforms/macos/Tests/__Snapshots__"

    /// An OS with its own set reads from it.
    func testAnOSWithItsOwnSetReadsFromIt() {
        let overlay = "\(base)/macOS27/SessionRowSnapshotTests"
        let directory = SnapshotReferenceSet.directory(
            testFile: testFile, osMajor: 27, isDirectory: { $0 == overlay })
        XCTAssertEqual(directory, overlay)
    }

    /// An OS without its own set reads the base set (`nil` is the snapshot
    /// library's default directory), even when another OS has one.
    func testAnOSWithoutItsOwnSetReadsTheBaseSet() {
        let otherOS = "\(base)/macOS27/SessionRowSnapshotTests"
        let directory = SnapshotReferenceSet.directory(
            testFile: testFile, osMajor: 26, isDirectory: { $0 == otherOS })
        XCTAssertNil(directory)
    }

    /// The set is chosen per suite file: another suite's directory for the
    /// same OS does not move this one.
    func testTheSetIsChosenPerSuite() {
        let otherSuite = "\(base)/macOS27/GroupViewSnapshotTests"
        let directory = SnapshotReferenceSet.directory(
            testFile: testFile, osMajor: 27, isDirectory: { $0 == otherSuite })
        XCTAssertNil(directory)
    }

    /// The real tree: every suite with a macOS 27 set has a base set of the
    /// same name, so an overlay never stands for a suite that no longer
    /// exists. Read from disk, never written.
    func testEveryOverlaySuiteHasABaseSuite() throws {
        let snapshots = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
            .appendingPathComponent("__Snapshots__", isDirectory: true)
        let fm = FileManager.default
        let overlays = try fm.contentsOfDirectory(atPath: snapshots.path)
            .filter { $0.hasPrefix("macOS") }
        XCTAssertFalse(overlays.isEmpty,
                       "no macOS<major> set under \(snapshots.path): the scan is vacuous")
        for overlay in overlays {
            let suites = try fm.contentsOfDirectory(
                atPath: snapshots.appendingPathComponent(overlay).path)
                .filter { !$0.hasPrefix(".") }
            XCTAssertFalse(suites.isEmpty, "\(overlay) holds no suite")
            for suite in suites {
                XCTAssertTrue(
                    SnapshotReferenceSet.existingDirectory(
                        snapshots.appendingPathComponent(suite).path),
                    "\(overlay)/\(suite) has no base set at __Snapshots__/\(suite)"
                )
            }
        }
    }
}
