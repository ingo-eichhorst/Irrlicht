package metrics

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"irrlicht/core/pkg/tailer"
)

// ledgerSchemaVersion aliases the canonical version stamped by
// tailer.GetLedgerState so load-side validation can never drift from the
// write side. See tailer.LedgerSchemaVersion for the bump history.
const ledgerSchemaVersion = tailer.LedgerSchemaVersion

// LedgerSuffix is the filename suffix used for per-session ledger files.
// Exposed so the daemon-startup orphan sweep can filter directory entries
// without re-encoding the convention.
const LedgerSuffix = ".ledger.json"

var ledgerDirOnce sync.Once

// ledgerDirOverride, when non-empty, replaces the default ledger directory.
// Set once at daemon startup via SetLedgerDir so a dev/test instance with
// IRRLICHT_HOME set keeps its per-session ledgers isolated from production
// rather than reading/pruning ~/.local/share/irrlicht/sessions.
var ledgerDirOverride string

// SetLedgerDir overrides the per-session ledger directory. Must be called
// before the first ledger operation (i.e. during startup, before ensureLedgerDir
// runs). A no-op when dir is empty.
func SetLedgerDir(dir string) { ledgerDirOverride = dir }

// ensureLedgerDir creates the ledger directory on the first call; subsequent
// calls are no-ops. Silent on error — a missing dir causes saveLedger to fail
// silently, which is acceptable.
func ensureLedgerDir() {
	ledgerDirOnce.Do(func() {
		dir, err := ledgerDir()
		if err != nil {
			return
		}
		_ = os.MkdirAll(dir, 0o755)
	})
}

// ledgerDir returns the directory where per-session ledger files are stored.
func ledgerDir() (string, error) {
	if ledgerDirOverride != "" {
		return ledgerDirOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "irrlicht", "sessions"), nil
}

// ledgerPath returns the filesystem path for the ledger of a given transcript.
// The name is a short SHA-256 prefix of the transcript path — collision-free
// for any realistic number of sessions and filesystem-safe on all platforms.
func ledgerPath(transcriptPath string) string {
	dir, err := ledgerDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, LedgerFilename(transcriptPath))
}

// LedgerFilename returns the basename of the ledger file for a transcript path.
// Exposed so the daemon-startup orphan sweep can compute the expected filenames
// for live sessions without re-implementing the SHA-256 scheme.
func LedgerFilename(transcriptPath string) string {
	h := sha256.Sum256([]byte(transcriptPath))
	return fmt.Sprintf("%x%s", h[:8], LedgerSuffix)
}

// LedgerDir returns the directory holding per-session ledger files.
// Exposed for the daemon-startup orphan sweep.
func LedgerDir() (string, error) { return ledgerDir() }

// loadLedger reads the ledger at path, returning nil on error or version mismatch.
// Silent on all errors so a missing or corrupt ledger just falls back to a fresh scan.
func loadLedger(path string) *tailer.LedgerState {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var s tailer.LedgerState
	if err := json.Unmarshal(data, &s); err != nil {
		return nil
	}
	if s.SchemaVersion != ledgerSchemaVersion {
		return nil
	}
	return &s
}

// saveLedger atomically writes state to path via a tmp-file + rename so a
// crash mid-write never leaves a corrupt ledger. Silent on error.
func saveLedger(path string, state tailer.LedgerState) {
	if path == "" {
		return
	}
	ensureLedgerDir()
	_ = writeLedger(path, state)
}

func writeLedger(path string, state tailer.LedgerState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
