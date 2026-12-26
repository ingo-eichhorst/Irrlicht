package antigravity

import (
	"net/url"
	"path/filepath"
	"strings"

	"irrlicht/core/pkg/sqlitero"
)

// agy keeps the folder a conversation was started in inside the store its
// tokens come from (see dbmetrics.go). It is the only place that names the
// folder of a session that runs no command and was started with `agy -i`: the
// transcript names a folder only in a run_command call, and agy adds to
// history.jsonl only for a prompt typed in its TUI (#2330).

// trajectory_metadata_blob protobuf field numbers, read from stores agy 1.6.4
// wrote on macOS:
//
//	msg(top) #1           -> one workspace, repeated; the launch folder's first,
//	                         also when --add-dir names a second one
//	  workspace #1 string -> its folder, a percent-encoded file:// URI
//	  workspace #2 string -> its git root
//
// The stores recorded in replaydata/ in June 2026 (their agy version was not
// noted) have the table and no folder in it, which reads as "no folder"
// (TestRecordedStoresHoldNoFolder).
const (
	fieldWorkspace    = 1
	fieldWorkspaceURI = 1
)

// readStoreFolder returns the folder the conversation was started in. The bool
// is false when there was nothing to read (no store, no row, a failed query),
// so asking again later can help; ("", true) means the store holds no folder.
//
// An IDE conversation is never read: what the IDE keeps in this table has not
// been looked at, and a folder would let DiscoverPID bind the conversation to a
// CLI process that happens to run in it.
func readStoreFolder(transcriptPath string) (string, bool) {
	dbPath := storePathForTranscript(transcriptPath)
	if dbPath == "" || strings.Contains(transcriptPath, "/"+ideBrainDir+"/") {
		return "", false
	}
	db, err := sqlitero.Open(dbPath)
	if err != nil {
		return "", false
	}
	defer db.Close()
	var blob []byte
	if err := db.QueryRow(`SELECT data FROM trajectory_metadata_blob WHERE id = 'main'`).Scan(&blob); err != nil {
		return "", false
	}
	return folderFromURI(string(protoBytesField(protoBytesField(blob, fieldWorkspace), fieldWorkspaceURI))), true
}

// folderFromURI returns the local path of a file:// URI, or "" for anything
// else: a remote workspace, a relative path, or agy's own scratch directory.
func folderFromURI(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Host != "" || !filepath.IsAbs(u.Path) || isScratchDir(u.Path) {
		return ""
	}
	return u.Path
}
