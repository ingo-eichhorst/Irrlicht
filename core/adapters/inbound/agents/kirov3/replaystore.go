package kirov3

import (
	"os"
	"path/filepath"
)

// StageReplayStore implements tailer.ReplayStoreStager (#2192): a recording
// holds session.json as transcript.json, and this puts it back under its own
// name beside the scratch transcript. The flat path is right either way, so no
// path is returned; without the file the replay runs without it.
func (p *Parser) StageReplayStore(tmpDir, recordingDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(recordingDir, "transcript.json"))
	if err != nil {
		return "", err
	}
	return "", os.WriteFile(filepath.Join(tmpDir, MetaFilename), data, 0o644) // #nosec G703 -- tmpDir is the replay's own scratch dir and the name is a constant
}
