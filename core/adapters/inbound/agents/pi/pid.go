package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
)

// DiscoverPID finds the Pi process owning a session by matching "pi" processes
// whose CWD equals the session's working directory. Pi's binary resolves to
// process name "pi" (despite being a Node.js script), so pgrep -x "pi" works.
//
// The caller has no cwd yet when a transcript has just appeared. The process is
// then looked up by what the transcript's first line says (startedFor).
func DiscoverPID(cwd, transcriptPath string, disambiguate func([]int) int) (int, error) {
	if cwd == "" {
		return startedFor(transcriptPath)
	}
	return processlifecycle.DiscoverPIDByCWD(ProcessName, cwd, disambiguate)
}

// headerDelay is the longest a pi may have run before the time in its new
// session's first line. With pi 1.12.0 on a busy Mac that was 0.1 to 1.1 s in 58
// starts, and at least 3.0 s in another one (2027-01-02).
const headerDelay = 10 * time.Second

// startedFor looks for the pi that was started for a new session: the only one
// in the session's directory that started just before the session did, and after
// every earlier session in the folder. It returns 0 for a session opened with
// /new or resumed, whose pi has run for longer or started later; those are found
// once the cwd is known.
//
// The directory alone is not enough here. A short `pi -p` may have ended
// already, and another pi running in the same directory is not its process.
// Given to it, the other one's session would be removed as replaced. That can
// still happen with a pi that started in those 10 seconds and has no session of
// its own yet, and in the lookup by directory, once the cwd is known.
func startedFor(transcriptPath string) (int, error) {
	file, err := os.Open(transcriptPath)
	if err != nil {
		return 0, nil
	}
	defer file.Close()
	var header struct {
		Type      string    `json:"type"`
		CWD       string    `json:"cwd"`
		Timestamp time.Time `json:"timestamp"`
	}
	if json.NewDecoder(file).Decode(&header) != nil || header.Type != "session" {
		return 0, nil
	}
	within := min(headerDelay, header.Timestamp.Sub(previousSession(transcriptPath, header.Timestamp)))
	return processlifecycle.PIDStartedJustBefore(ProcessName, header.CWD, header.Timestamp, within)
}

// previousSession returns when the last session before at began, among those in
// transcriptPath's folder, or the zero time. pi names a file after the time in
// its first line, as 2027-01-01T23-38-58-210Z_<uuid>.jsonl: the two agreed in
// all 60 files of pi 1.12.0 compared on 2027-01-02.
func previousSession(transcriptPath string, at time.Time) time.Time {
	entries, _ := os.ReadDir(filepath.Dir(transcriptPath))
	var last time.Time
	for _, e := range entries {
		stamp, _, _ := strings.Cut(e.Name(), "_")
		ms := strings.LastIndexByte(stamp, '-')
		if ms < 0 {
			continue
		}
		began, err := time.Parse("2006-01-02T15-04-05.000Z", stamp[:ms]+"."+stamp[ms+1:])
		if err == nil && began.Before(at) && began.After(last) {
			last = began
		}
	}
	return last
}
