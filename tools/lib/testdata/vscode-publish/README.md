# vscode-publish fixtures

Registry responses that `tools/lib/vscode-publish_test.sh` serves through its
stub `vsce` and `curl`, so that `tools/vscode-publish.sh` parses the shapes
the registries really return. Each one was probed on 2026-12-12 with the
command below. None of them needed a credential.

| File | Produced by | What it shows |
|---|---|---|
| `marketplace-show-missing.txt` | `platforms/vscode/node_modules/.bin/vsce show irrlicht.irrlicht-vscode --json` (vsce 4.1.1, the lockfile pin) | For an extension that is not on the Marketplace, vsce prints `undefined` and exits **0**. Exit status alone does not distinguish "not published" from "found". |
| `marketplace-show-found.json` | `vsce show johnpapa.vscode-peacock --json` (vsce 4.1.1), trimmed with `jq '{extensionId, extensionName, displayName, publisher: {publisherId: .publisher.publisherId, publisherName: .publisher.publisherName, displayName: .publisher.displayName}, flags, lastUpdated, publishedDate, versions: [.versions[0:3][] \| {version, flags, lastUpdated}], versionsTruncated}'` | A published extension. Its versions are listed under `.versions[].version`, newest first. The untrimmed output was 114 KB. |
| `openvsx-404.json` | `curl -sS https://open-vsx.org/api/irrlicht/irrlicht-vscode/0.6.11` (HTTP 404) | The per-version endpoint for a version that does not exist. The same body comes back when the namespace does not exist either (`irrlicht` was unclaimed when probed). |
| `openvsx-200.json` | `curl -sS https://open-vsx.org/api/johnpapa/vscode-peacock/4.5.0` (HTTP 200) | The per-version endpoint for a published version. The stub rewrites `.namespace`, `.name` and `.version` to the extension under test. |

The tests use version 0.6.11, so `openvsx-404.json` is served verbatim.
