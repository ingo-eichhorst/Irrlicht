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
	// The newest segment, here the empty one Vibe can open at a turn end.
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

// Red-first (#2188, one sample + source constant): a subagent's store,
// unified/child-<24 hex>/, is not a top-level session's folder, so the shared
// path rule names none for its segments (see the vibe adapter's
// TestUnifiedChildStoreIsNotASession for the measurement).
func TestVibeUnifiedSessionDir_ChildStore(t *testing.T) {
	child := filepath.Join("/x", "unified", "child-d21b4c8ff71a3c91b862ce47", "journal", "0000000000000068.jsonl")
	if got := VibeUnifiedSessionDir(child); got != "" {
		t.Errorf("VibeUnifiedSessionDir(child segment) = %q, want \"\"", got)
	}
	// The cwd fallback follows the same rule: even with a meta.json in the
	// child's folder (the measured child had none), it names no cwd for it.
	childDir := filepath.Join(t.TempDir(), "unified", "child-d21b4c8ff71a3c91b862ce47")
	if err := os.MkdirAll(filepath.Join(childDir, "journal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(childDir, "meta.json"), []byte(`{"environment":{"working_directory":"/p"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ExtractCWDFromVibeMetaJSON(filepath.Join(childDir, "journal", "0000000000000068.jsonl")); got != "" {
		t.Errorf("ExtractCWDFromVibeMetaJSON(child segment) = %q, want \"\"", got)
	}
	top := filepath.Join("/x", "unified", "b82ca26f-b8d0-c8a1-54b8-192374a89fe1", "journal", "0000000000000060.jsonl")
	if got, want := VibeUnifiedSessionDir(top), filepath.Join("/x", "unified", "b82ca26f-b8d0-c8a1-54b8-192374a89fe1"); got != want {
		t.Errorf("VibeUnifiedSessionDir(top-level segment) = %q, want %q", got, want)
	}
}

// TestVibeUnifiedFolders pins the folder-level form of the 3.x path rule
// (#2189), which the mistral-vibe hook receiver reads a post_agent's
// transcript_path with: every unified/<name> folder is a store, and only a
// store that is not a subagent's child-* is a session's folder.
func TestVibeUnifiedFolders(t *testing.T) {
	tests := []struct {
		dir            string
		store, session bool
	}{
		{"/x/unified/3c53f235-2558-1fcc-5cb8-2061bf37a916", true, true},
		{"/x/unified/child-51dcb0ede879714065413aa2", true, false},
		{"/x/3c53f235-2558-1fcc-5cb8-2061bf37a916", false, false},                 // a 2.x session folder
		{"/x/unified/3c53f235-2558-1fcc-5cb8-2061bf37a916/journal", false, false}, // inside a store
		{"/x/unified", false, false},
		{"/unified", false, false},
	}
	for _, tt := range tests {
		dir := filepath.FromSlash(tt.dir)
		if got := IsVibeUnifiedStore(dir); got != tt.store {
			t.Errorf("IsVibeUnifiedStore(%q) = %v, want %v", dir, got, tt.store)
		}
		if got := IsVibeUnifiedSessionFolder(dir); got != tt.session {
			t.Errorf("IsVibeUnifiedSessionFolder(%q) = %v, want %v", dir, got, tt.session)
		}
	}
	if got, want := VibeUnifiedJournalDir(filepath.FromSlash("/x/unified/s")), filepath.FromSlash("/x/unified/s/journal"); got != want {
		t.Errorf("VibeUnifiedJournalDir = %q, want %q", got, want)
	}
}
