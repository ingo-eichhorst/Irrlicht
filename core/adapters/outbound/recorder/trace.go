package recorder

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

// NewJSONLTracer opens the decision trace that belongs to the recording at
// recordingPath: <dir>/trace/<stem>.jsonl, where <dir>/<stem>.jsonl is the
// recording. Naming it after the recording is what pairs the two, so a
// directory holding several daemon runs still says which trace is whose.
func NewJSONLTracer(recordingPath string) (*jsonlTracer, error) {
	dir := filepath.Join(filepath.Dir(recordingPath), TraceDirName)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("create trace dir: %w", err)
	}
	stem := strings.TrimSuffix(filepath.Base(recordingPath), filepath.Ext(recordingPath))
	jf, err := openJSONLFile(filepath.Join(dir, stem+".jsonl"))
	if err != nil {
		return nil, fmt.Errorf("create trace file: %w", err)
	}
	return &jsonlTracer{jf}, nil
}

// Trace writes one decision-trace line.
func (t *jsonlTracer) Trace(line lifecycle.PassTrace) {
	t.write(line)
}
