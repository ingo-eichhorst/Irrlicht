package pi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/internal/fakeproc"
)

// startPi runs a stand-in called pi in dir and returns its pid.
func startPi(t *testing.T, dir string) int {
	t.Helper()
	cmd := fakeproc.Command(t, filepath.Join(t.TempDir(), "pi"))
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// newSession writes the file of a session that began at the given time in cwd,
// named as pi names it, and returns its path.
func newSession(t *testing.T, folder, cwd string, at time.Time) string {
	t.Helper()
	stamp := at.UTC().Format("2006-01-02T15:04:05.000Z")
	path := filepath.Join(folder, strings.NewReplacer(":", "-", ".", "-").Replace(stamp)+"_s.jsonl")
	line := fmt.Sprintf(`{"type":"session","version":3,"id":"s","timestamp":%q,"cwd":%q}`, stamp, cwd)
	if err := os.WriteFile(path, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A new transcript's event carries no directory. Its pi was found only by the
// 5s refresh, and one that ended sooner was never found (#2374).
func TestDiscoverPID_FindsThePiANewSessionWasStartedIn(t *testing.T) {
	dir, folder := t.TempDir(), t.TempDir()
	before := time.Now()
	pid := startPi(t, dir)
	after := time.Now() // pi started in between, however slow the machine is

	for _, tc := range []struct {
		name string
		path string
		want int
	}{
		{"session of this pi", newSession(t, folder, dir, after.Add(time.Second)), pid},
		// The sessions of other pis that have ended. This one only runs in the
		// same directory.
		{"this pi has a session already", newSession(t, folder, dir, after.Add(2*time.Second)), 0},
		{"this pi had run for longer", newSession(t, t.TempDir(), dir, after.Add(headerDelay+time.Second)), 0},
		{"this pi started later", newSession(t, t.TempDir(), dir, before.Add(-time.Second)), 0},
		{"another directory", newSession(t, t.TempDir(), t.TempDir(), after.Add(time.Second)), 0},
		{"no transcript", filepath.Join(dir, "none.jsonl"), 0},
	} {
		got, err := DiscoverPID("", tc.path, nil)
		// An error is no answer yet, and the daemon asks again: on a loaded Mac
		// the lsof behind it can run into its time limit.
		for deadline := time.Now().Add(time.Minute); err != nil && time.Now().Before(deadline); {
			got, err = DiscoverPID("", tc.path, nil)
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: pid %d (%v), want %d", tc.name, got, err, tc.want)
		}
	}
}
