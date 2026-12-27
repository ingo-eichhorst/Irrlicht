package kirov3

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// stagedMetaFilename is the name a recording gives its session.json: the slot
// kiro-cli's metadata sidecar already has (tools/curate-lifecycle-fixture.sh).
const stagedMetaFilename = "transcript.json"

// StageReplayStore implements tailer.ReplayStoreStager (#2192). Live, the
// parser reads session.json from the transcript's directory. A recording holds
// it as transcript.json, so this puts it back under its own name beside the
// scratch transcript. A recording without one replays without it: "" keeps the
// engine's flat path.
func (p *Parser) StageReplayStore(tmpDir, recordingDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(recordingDir, stagedMetaFilename))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, MetaFilename), data, 0o644); err != nil { // #nosec G703 -- tmpDir is the replay's own scratch dir and the name is a constant
		return "", err
	}
	return filepath.Join(tmpDir, TranscriptFilename), nil
}
