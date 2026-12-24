import AppKit
import SnapshotTesting
import XCTest

/// Which committed reference set a pinned-image snapshot is graded against.
///
/// ## Why there is more than one set
///
/// The base set, `Tests/__Snapshots__/<Suite>/`, was recorded on macOS 26, and
/// the Factory host (macOS 26.6.1) passes all of it. On macOS 27.0.1 every one
/// of its 63 references fails, in two strict runs on 2026-12-23 that failed
/// identically. The pixels were diffed: the differences sit on glyph edges, at
/// a maximum delta of 9 to 154 out of 255 per image, while layout, colour and chart
/// geometry match. Text rasterisation changed between the two OS releases.
/// That was measured on three images by eye and on all 63 by the numbers. No
/// input to the test reaches it, so no pin in `PinnedSnapshotHost` can close it.
///
/// docs/swift-testing.md rules out the two shortcuts, and both still stand:
/// re-recording the base set would turn the macOS 26 hosts red, and a
/// tolerance wide enough to absorb glyph drift also passes a missing element.
/// So each macOS major version whose rendering differs gets its own complete
/// set, `Tests/__Snapshots__/macOS<major>/<Suite>/`, and a run is graded
/// against the set for the OS it runs on. Each set is still compared byte for
/// byte, and no reference is shared between OS versions.
///
/// ## The rule
///
/// A suite reads from `__Snapshots__/macOS<major>/<Suite>/` when that directory
/// exists, and from the base set otherwise. The decision is per suite file and
/// not per reference: falling back for one missing file would grade a new test
/// against a picture taken on another OS without saying so. A suite with an
/// overlay but no reference for a new test records it there and fails, as a
/// missing reference always does.
///
/// Recording a new OS version: create the empty directory
/// `Tests/__Snapshots__/macOS<major>/<Suite>/` for each suite and run the suite
/// once. The snapshot library's default record mode (`.missing`) writes every
/// reference and fails. The second run must then pass.
enum SnapshotReferenceSet {
    /// The directory, under `__Snapshots__`, that holds one macOS major
    /// version's references.
    static func overlayFolderName(osMajor: Int) -> String { "macOS\(osMajor)" }

    /// The directory a suite's references are read from, or `nil` for the base
    /// set, which is the snapshot library's own default
    /// (`<dir of testFile>/__Snapshots__/<file name>`).
    ///
    /// Pure, so both OS arms can be driven on any one host: see
    /// `SnapshotReferenceSetTests`.
    static func directory(testFile: String, osMajor: Int,
                          isDirectory: (String) -> Bool) -> String? {
        let fileURL = URL(fileURLWithPath: testFile, isDirectory: false)
        let overlay = fileURL.deletingLastPathComponent()
            .appendingPathComponent("__Snapshots__", isDirectory: true)
            .appendingPathComponent(overlayFolderName(osMajor: osMajor), isDirectory: true)
            .appendingPathComponent(fileURL.deletingPathExtension().lastPathComponent,
                                    isDirectory: true)
        return isDirectory(overlay.path) ? overlay.path : nil
    }

    /// The macOS major version this process runs on.
    static var runningOSMajor: Int {
        ProcessInfo.processInfo.operatingSystemVersion.majorVersion
    }

    static func existingDirectory(_ path: String) -> Bool {
        var isDirectory: ObjCBool = false
        return FileManager.default.fileExists(atPath: path, isDirectory: &isDirectory)
            && isDirectory.boolValue
    }
}

/// `assertSnapshot` for the pinned-image strategy: the same as the snapshot
/// library's, except that it reads the reference set for the running OS.
///
/// The library's function is generic over `Value` and `Format`. This one names
/// both types, and Swift's overload ranking prefers the non-generic match, so
/// every assertion of a `PinnedSnapshotHost` resolves here without its call
/// site changing. The evidence that the call sites really do resolve here is
/// the macOS 27 run: the macOS 27 references are reachable only through this
/// function, and all 63 assertions pass against them there, where the base set
/// fails every one.
func assertSnapshot(
    of value: @autoclosure () throws -> PinnedSnapshotHost,
    as snapshotting: Snapshotting<PinnedSnapshotHost, NSImage>,
    named name: String? = nil,
    record: SnapshotTestingConfiguration.Record? = nil,
    timeout: TimeInterval = 5,
    fileID: StaticString = #fileID,
    file filePath: StaticString = #filePath,
    testName: String = #function,
    line: UInt = #line,
    column: UInt = #column
) {
    let directory = SnapshotReferenceSet.directory(
        testFile: "\(filePath)",
        osMajor: SnapshotReferenceSet.runningOSMajor,
        isDirectory: SnapshotReferenceSet.existingDirectory
    )
    let failure = verifySnapshot(
        of: try value(),
        as: snapshotting,
        named: name,
        record: record,
        snapshotDirectory: directory,
        timeout: timeout,
        fileID: fileID,
        file: filePath,
        testName: testName,
        line: line,
        column: column
    )
    if let failure {
        XCTFail(failure, file: filePath, line: line)
    }
}
