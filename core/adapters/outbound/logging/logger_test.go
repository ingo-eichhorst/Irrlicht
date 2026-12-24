package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tenMiB is the documented size limit of events.log, written out rather than
// taken from maxLogSize so that a changed limit fails here.
const tenMiB = 10 * 1024 * 1024

// logOneLineAt plants an events.log of the given size that starts with marker,
// logs one short line to it and closes it again. The file is sparse, so the
// size costs nothing.
func logOneLineAt(t *testing.T, logPath, marker string, size int64) {
	t.Helper()
	if err := os.WriteFile(logPath, []byte(marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(logPath, size); err != nil {
		t.Fatal(err)
	}
	logger, err := newWithPath(logPath)
	if err != nil {
		t.Fatalf("newWithPath: %v", err)
	}
	logger.LogInfo("test", "", "short line")
	if err := logger.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// startsWith reports whether the file at path begins with marker.
func startsWith(t *testing.T, path, marker string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Errorf("open %s: %v", filepath.Base(path), err)
		return false
	}
	defer f.Close()
	head := make([]byte, len(marker)+1)
	if _, err := f.Read(head); err != nil {
		t.Errorf("read %s: %v", filepath.Base(path), err)
		return false
	}
	return string(head) == marker+"\n"
}

func TestLogger_RotatesAtTenMiB(t *testing.T) {
	// One KiB below the limit a short line still fits.
	logPath := filepath.Join(t.TempDir(), "events.log")
	logOneLineAt(t, logPath, "old", tenMiB-1024)
	if _, err := os.Stat(logPath + ".1"); !os.IsNotExist(err) {
		t.Errorf("rotated before the limit: stat events.log.1: %v, want not-exist", err)
	}

	// One byte below it the line would cross the limit, so it opens a new file.
	logPath = filepath.Join(t.TempDir(), "events.log")
	logOneLineAt(t, logPath, "old", tenMiB-1)
	if !startsWith(t, logPath+".1", "old") {
		t.Error("events.log.1 is not the old log")
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 1 || !strings.Contains(string(data), "short line") {
		t.Errorf("events.log after rotation = %.200q, want only the new line", data)
	}
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("events.log after rotation: mode %o, want 600", got)
	}
}

func TestLogger_KeepsFiveRotatedFiles(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "events.log")
	const rounds = 7
	for i := 1; i <= rounds; i++ {
		logOneLineAt(t, logPath, fmt.Sprintf("log %d", i), tenMiB-1)
	}
	// events.log.1 is the newest: 7, 6, 5, 4, 3. Logs 1 and 2 are gone.
	for n := 1; n <= 5; n++ {
		want := fmt.Sprintf("log %d", rounds+1-n)
		if path := fmt.Sprintf("%s.%d", logPath, n); !startsWith(t, path, want) {
			t.Errorf("events.log.%d is not %q", n, want)
		}
	}
	files, err := filepath.Glob(logPath + "*")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 6 {
		t.Errorf("%d log files after %d rotations, want 6 (events.log and five older): %v", len(files), rounds, files)
	}
}

func TestLogger_FilePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	logPath := filepath.Join(dir, "events.log")
	logger, err := newWithPath(logPath)
	if err != nil {
		t.Fatalf("newWithPath: %v", err)
	}
	defer logger.Close()
	logger.LogInfo("test", "", "hello")

	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("log perm: got %o, want 0600", got)
	}
}
