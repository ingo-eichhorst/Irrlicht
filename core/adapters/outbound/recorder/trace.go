package recorder

import (
	"fmt"
	"os"
	"path/filepath"

	"irrlicht/core/domain/lifecycle"
)

// TraceDirName is the subdirectory of the recordings directory that holds the
// per-pass decision traces (#2222).
//
// A subdirectory rather than a sibling file, because every reader of the
// recordings directory takes its *.jsonl files at depth one as recordings:
// tools/onboarding-factory/scripts/lib/pick-recording.sh (find -maxdepth 1,
// then sort|tail -n1 or head -n1) and the History concurrency tracker
// (os.ReadDir, skipping directories). A trace beside the recording would be
// picked as the recording, or parsed as lifecycle events.
const TraceDirName = "trace"

// jsonlTracer writes the decision trace as one JSON object per line. It is safe
// for concurrent use: bypass transitions are traced from HTTP hook handlers
// while the event loop traces classify passes.
type jsonlTracer struct {
	*jsonlFile
}

// TracePath is where the decision trace of the recording at recordingPath
// lives: <dir>/trace/<name>, where <dir>/<name> is the recording. Naming it
// after the recording is what pairs the two, so a directory holding several
// daemon runs still says which trace is whose. The daemon writes there
// (NewJSONLTracer) and `of explain` reads there.
func TracePath(recordingPath string) string {
	return filepath.Join(filepath.Dir(recordingPath), TraceDirName, filepath.Base(recordingPath))
}

// NewJSONLTracer opens the decision trace that belongs to the recording at
// recordingPath, at TracePath(recordingPath).
func NewJSONLTracer(recordingPath string) (*jsonlTracer, error) {
	path := TracePath(recordingPath)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("create trace dir: %w", err)
	}
	jf, err := openJSONLFile(path)
	if err != nil {
		return nil, fmt.Errorf("create trace file: %w", err)
	}
	return &jsonlTracer{jf}, nil
}

// Trace writes one decision-trace line.
func (t *jsonlTracer) Trace(line lifecycle.PassTrace) {
	t.write(line)
}
