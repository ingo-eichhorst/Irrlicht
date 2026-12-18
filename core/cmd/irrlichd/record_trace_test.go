package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRecordTrace boots the real daemon twice (#2222). The names are short on
// purpose: the daemon's socket lives under t.TempDir(), whose path carries the
// test name, and a long name pushes it past the 104-byte sun_path limit, so
// the daemon never binds (seen with the first, longer name).
//
// With recording on, the decision trace opens beside the recording, in the
// trace/ subdirectory and under the recording's own stem — that pairing is the
// only thing that says which trace belongs to which run. With recording off,
// the opt-in rule (#757) holds for the trace too: no trace directory is ever
// created.
func TestRecordTrace(t *testing.T) {
	bin := buildIrrlichd(t)

	t.Run("on", func(t *testing.T) {
		recordings := filepath.Join(t.TempDir(), "recordings")
		d := bootSmokeDaemon(t, bin, "IRRLICHT_RECORD=1", "IRRLICHT_RECORDINGS_DIR="+recordings)
		d.shutdown(t)

		raw, err := filepath.Glob(filepath.Join(recordings, "*.jsonl"))
		if err != nil || len(raw) != 1 {
			t.Fatalf("want exactly one recording in %s, got %v (err %v)", recordings, raw, err)
		}
		trace := filepath.Join(recordings, "trace", filepath.Base(raw[0]))
		if _, err := os.Stat(trace); err != nil {
			t.Errorf("the decision trace for %s is missing at %s: %v", filepath.Base(raw[0]), trace, err)
		}
	})

	t.Run("off", func(t *testing.T) {
		d := bootSmokeDaemon(t, bin, "IRRLICHT_RECORDINGS_DIR=")
		d.shutdown(t)

		if _, err := os.Stat(filepath.Join(d.stateDir, "recordings", "trace")); !os.IsNotExist(err) {
			t.Errorf("a daemon without --record created a trace directory (stat err = %v)", err)
		}
	})
}
