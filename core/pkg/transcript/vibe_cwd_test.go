package transcript

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtractCWDFromVibeMetaJSON(t *testing.T) {
	dir := t.TempDir()
	transcriptPath := filepath.Join(dir, "messages.jsonl")

	// No sidecar at all.
	if got := ExtractCWDFromVibeMetaJSON(transcriptPath); got != "" {
		t.Errorf("no sidecar: got %q, want empty", got)
	}

	// Real meta.json shape: cwd nested under environment.working_directory,
	// alongside unrelated top-level fields the decoder must ignore.
	sidecar := filepath.Join(dir, "meta.json")
	body := `{"session_id":"abc","git_branch":"main","environment":{"working_directory":"/Users/test/project"},"loops":[]}`
	if err := os.WriteFile(sidecar, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ExtractCWDFromVibeMetaJSON(transcriptPath); got != "/Users/test/project" {
		t.Errorf("got %q, want /Users/test/project", got)
	}

	// Malformed sidecar.
	if err := os.WriteFile(sidecar, []byte(`not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ExtractCWDFromVibeMetaJSON(transcriptPath); got != "" {
		t.Errorf("malformed: got %q, want empty", got)
	}

	// Non-vibe transcript filenames never have this sidecar convention.
	if got := ExtractCWDFromVibeMetaJSON(filepath.Join(dir, "chat.jsonl")); got != "" {
		t.Errorf("non-vibe filename: got %q, want empty", got)
	}
}

// Red-first (#2188 review): a Vibe 3.x session's meta.json sits in its
// unified/<id>/ folder, two levels above the journal segment the watcher
// reports, so the cwd fallback must look there. Without it the detector's
// orphan check (isLiveStaleSession) found no cwd for any 3.x segment and
// skipped a live session that had been idle past orphanTranscriptAge.
func TestExtractCWDFromVibeMetaJSON_UnifiedSegment(t *testing.T) {
	sessionDir := filepath.Join(t.TempDir(), "unified", "6fa8ed43-24d0-e578-676b-b084370488a3")
	journal := filepath.Join(sessionDir, "journal")
	if err := os.MkdirAll(journal, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"environment":{"working_directory":"/Users/test/project"},"config":{"active_model":"m"}}`
	if err := os.WriteFile(filepath.Join(sessionDir, "meta.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// The newest segment is the empty one Vibe creates at a turn end.
	segment := filepath.Join(journal, "0000000000000079.jsonl")
	if got := ExtractCWDFromVibeMetaJSON(segment); got != "/Users/test/project" {
		t.Errorf("3.x segment: got %q, want /Users/test/project from unified/<id>/meta.json", got)
	}
	for _, p := range []string{
		filepath.Join(journal, "79.jsonl"),                                            // not a 16-digit segment name
		filepath.Join(sessionDir, "0000000000000079.jsonl"),                           // not under journal/
		filepath.Join(t.TempDir(), "other", "x", "journal", "0000000000000079.jsonl"), // not under unified/
	} {
		if got := ExtractCWDFromVibeMetaJSON(p); got != "" {
			t.Errorf("%s: got %q, want empty", p, got)
		}
	}
}
