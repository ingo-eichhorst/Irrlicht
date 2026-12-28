package antigravity

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite" // registers the "sqlite" driver for database/sql

	"irrlicht/core/pkg/tailer"
)

// folderBlob builds a trajectory_metadata_blob in the shape agy 1.6.4 writes:
//
//	#1 workspace { #1 = launch folder URI; #2 = git root URI }; #4 = conversation id
//
// one #1 per workspace, the launch folder's first (a second one is --add-dir).
func folderBlob(uris ...string) []byte {
	var out []byte
	for _, uri := range uris {
		ws := append(pbBytes(1, []byte(uri)), pbBytes(2, []byte("file:///git/root"))...)
		out = append(out, pbBytes(1, ws)...)
	}
	return append(out, pbBytes(4, []byte("abc-123"))...)
}

// writeFolder gives a store made by writeStore the table agy keeps the folder
// in. A nil blob leaves the table without its row.
func writeFolder(t *testing.T, transcriptPath string, blob []byte) {
	t.Helper()
	db, err := sql.Open("sqlite", storePathForTranscript(transcriptPath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS trajectory_metadata_blob (id text DEFAULT "main", data blob, PRIMARY KEY (id))`); err != nil {
		t.Fatal(err)
	}
	if blob == nil {
		return
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO trajectory_metadata_blob (id, data) VALUES ('main', ?)`, blob); err != nil {
		t.Fatal(err)
	}
}

// writeHistory writes the prompt index agy keeps for prompts typed in its TUI.
func writeHistory(t *testing.T, root, conv, workspace string) {
	t.Helper()
	entry := `{"display":"hi","workspace":"` + workspace + `","conversationId":"` + conv + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(root, "history.jsonl"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
}

func parserAt(path string) *Parser {
	p := &Parser{}
	p.SetTranscriptPath(path)
	return p
}

func promptLine() map[string]any {
	return line("USER_EXPLICIT", "USER_INPUT", 0, "<USER_REQUEST>\nhi\n</USER_REQUEST>", nil)
}

func answerLine() map[string]any {
	return line("MODEL", "PLANNER_RESPONSE", 1, "Paris", nil)
}

// TestFolderFromStoreWithoutAToolCall is #2330's defect test: a session that
// runs no command names no folder in its transcript, and `agy -i` writes no
// history entry either, so the store is the only place that has it.
func TestFolderFromStoreWithoutAToolCall(t *testing.T) {
	tests := []struct {
		name string
		uris []string
		want string
	}{
		{"plain folder", []string{"file:///work/repo"}, "/work/repo"},
		{"percent-encoded folder", []string{"file:///work/my%20repo%20%C3%BC/50%25%23x"}, "/work/my repo ü/50%#x"},
		{"the launch folder comes before one from --add-dir", []string{"file:///work/repo", "file:///work/other"}, "/work/repo"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tp := writeStore(t, t.TempDir(), "abc-123", nil)
			writeFolder(t, tp, folderBlob(tc.uris...))
			p := parserAt(tp)
			for _, l := range []map[string]any{promptLine(), answerLine()} {
				if ev := p.ParseLine(l); ev.CWD != tc.want {
					t.Errorf("%v: CWD = %q, want %q", l["type"], ev.CWD, tc.want)
				}
			}
		})
	}
}

// TestFolderFromStoreWrittenLate: the folder is asked for again at the end of
// the turn when the store did not have it at the prompt.
func TestFolderFromStoreWrittenLate(t *testing.T) {
	tp := writeStore(t, t.TempDir(), "abc-123", nil)
	writeFolder(t, tp, nil)
	p := parserAt(tp)
	if ev := p.ParseLine(promptLine()); ev.CWD != "" {
		t.Fatalf("CWD = %q before the store holds a folder, want none", ev.CWD)
	}
	writeFolder(t, tp, folderBlob("file:///work/repo"))
	if ev := p.ParseLine(answerLine()); ev.CWD != "/work/repo" {
		t.Errorf("CWD = %q at the turn's end, want /work/repo", ev.CWD)
	}
}

// assertRunCommandFolder checks that an event names the folder the tests' tool
// call ran in.
func assertRunCommandFolder(t *testing.T, ev *tailer.ParsedEvent) {
	t.Helper()
	if ev.CWD != "/work/repo/sub" {
		t.Errorf("CWD = %q, want the run_command folder", ev.CWD)
	}
}

// assertPromptNamesNoFolder checks that a prompt in the transcript gets no folder.
func assertPromptNamesNoFolder(t *testing.T, transcriptPath string) {
	t.Helper()
	if ev := parserAt(transcriptPath).ParseLine(promptLine()); ev.CWD != "" {
		t.Errorf("CWD = %q, want none", ev.CWD)
	}
}

// TestFolderFromStoreYields holds the locks: what names the folder today keeps
// naming it, and what has no folder to give stays silent.
func TestFolderFromStoreYields(t *testing.T) {
	t.Run("a tool call's folder wins", func(t *testing.T) {
		tp := writeStore(t, t.TempDir(), "abc-123", nil)
		writeFolder(t, tp, folderBlob("file:///work/repo"))
		p := parserAt(tp)
		p.ParseLine(promptLine())
		assertRunCommandFolder(t, p.ParseLine(line("MODEL", "PLANNER_RESPONSE", 1, "", runCommand("/work/repo/sub"))))
		if ev := p.ParseLine(answerLine()); ev.CWD != "/work/repo/sub" {
			t.Errorf("CWD = %q on the next line, want the run_command folder", ev.CWD)
		}
	})
	t.Run("a tool call's folder wins over a store written after it", func(t *testing.T) {
		tp := writeStore(t, t.TempDir(), "abc-123", nil)
		p := parserAt(tp)
		p.ParseLine(line("MODEL", "PLANNER_RESPONSE", 1, "", runCommand("/work/repo/sub")))
		writeFolder(t, tp, folderBlob("file:///work/repo"))
		assertRunCommandFolder(t, p.ParseLine(answerLine()))
	})
	t.Run("a history entry wins", func(t *testing.T) {
		root := t.TempDir()
		tp := writeStore(t, root, "abc-123", nil)
		writeFolder(t, tp, folderBlob("file:///work/repo"))
		writeHistory(t, root, "abc-123", "/work/moved")
		p := parserAt(tp)
		for _, l := range []map[string]any{promptLine(), answerLine()} {
			if ev := p.ParseLine(l); ev.CWD != "/work/moved" {
				t.Errorf("CWD = %q, want the history entry's folder", ev.CWD)
			}
		}
	})
	t.Run("a history entry wins when it comes after the store's folder", func(t *testing.T) {
		root := t.TempDir()
		tp := writeStore(t, root, "abc-123", nil)
		writeFolder(t, tp, folderBlob("file:///work/repo"))
		p := parserAt(tp)
		if ev := p.ParseLine(promptLine()); ev.CWD != "/work/repo" {
			t.Fatalf("CWD = %q before the entry, want the store's folder", ev.CWD)
		}
		writeHistory(t, root, "abc-123", "/work/moved")
		if ev := p.ParseLine(answerLine()); ev.CWD != "/work/moved" {
			t.Errorf("CWD = %q at the turn's end, want the history entry's folder", ev.CWD)
		}
	})
	t.Run("an IDE conversation is left alone", func(t *testing.T) {
		tp := writeStore(t, filepath.Join(t.TempDir(), ".gemini", "antigravity"), "abc-123", nil)
		writeFolder(t, tp, folderBlob("file:///work/repo"))
		if ev := parserAt(tp).ParseLine(promptLine()); ev.CWD != "" {
			t.Errorf("CWD = %q for an IDE conversation, want none", ev.CWD)
		}
	})
	for name, blob := range map[string][]byte{
		"no row":                          nil,
		"no folder in it":                 pbBytes(4, []byte("abc-123")),
		"a remote folder":                 folderBlob("vscode-remote://ssh-remote+host/work/repo"),
		"a file on another host":          folderBlob("file://host/work/repo"),
		"agy's own scratch folder":        folderBlob("file:///home/u/.gemini/antigravity-cli/scratch"),
		"garbage":                         {0xff, 0x01, 0x02},
		"a length past the end of an int": {0x0a, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
	} {
		t.Run("no folder: "+name, func(t *testing.T) {
			tp := writeStore(t, t.TempDir(), "abc-123", nil)
			writeFolder(t, tp, blob)
			assertPromptNamesNoFolder(t, tp)
		})
	}
	t.Run("no folder: no store", func(t *testing.T) {
		tp := filepath.Join(t.TempDir(), "brain", "abc-123", ".system_generated", "logs", transcriptFilename)
		assertPromptNamesNoFolder(t, tp)
	})
}

// TestRecordedStoresHoldNoFolder reads the stores real agy runs left in
// replaydata/ before it kept the folder there. They must answer "no folder"
// rather than fail or yield something else.
func TestRecordedStoresHoldNoFolder(t *testing.T) {
	stores, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "..", "replaydata", "agents",
		"antigravity", "scenarios", "*", "recordings", "*", "store", "conversations", "*.db"))
	if err != nil || len(stores) == 0 {
		t.Fatalf("found no recorded store (err %v): this test has nothing to read", err)
	}
	for _, src := range stores {
		recording := filepath.Dir(filepath.Dir(filepath.Dir(src)))
		tp, err := (&Parser{}).StageReplayStore(t.TempDir(), recording)
		if err != nil {
			t.Fatal(err)
		}
		if folder, answered := readStoreFolder(tp); folder != "" || !answered {
			t.Errorf("%s: readStoreFolder = (%q, %v), want no folder from a store that answered", src, folder, answered)
		}
	}
}
