package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/pkg/tailer"
)

var historyEnd = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// limitLine is a made-up limit record with one 7-day window.
func limitLine(at time.Time, used float64) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":`+
		`{"limit_id":"codex","primary":{"used_percent":%v,"window_minutes":10080,"resets_at":1780900000},"secondary":null,"plan_type":"team"}}}`,
		at.Format(time.RFC3339Nano), used)
}

// writeHistory writes session files under a new CODEX_HOME. The names are
// relative to its sessions folder.
func writeHistory(t *testing.T, files map[string]string) string {
	t.Helper()
	root := codexSessionsRoot(t)
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Dir(root)
}

// readHistory returns the percentages ReadLimitHistory finds from 400 days
// before historyEnd on, sorted.
func readHistory(t *testing.T, granted func() bool) ([]float64, error) {
	t.Helper()
	var got []float64
	err := ReadLimitHistory(context.Background(), granted, historyEnd.AddDate(0, 0, -400),
		func(s *tailer.RateLimitSnapshot) { got = append(got, s.Windows[0].UsedPercent) })
	slices.Sort(got)
	return got, err
}

func TestReadLimitHistory(t *testing.T) {
	at := historyEnd.Add(-time.Hour)
	quoted := strings.ReplaceAll(limitLine(at, 91), `"`, `\"`)
	writeHistory(t, map[string]string{
		"2026/05/01/rollout-a.jsonl": strings.Join([]string{
			`{"timestamp":"2026-06-01T11:00:00Z","type":"session_meta","payload":{"id":"x"}}`,
			limitLine(at, 1),
			`{"timestamp":"2026-06-01T11:00:00Z","type":"response_item","payload":{"type":"message","content":"` + quoted + `"}}`,
			// The key on another kind of record, and a record without limits.
			strings.Replace(limitLine(at, 92), `"token_count"`, `"other"`, 1),
			strings.Replace(limitLine(at, 93), `"event_msg"`, `"response_item"`, 1),
			`{"timestamp":"2026-06-01T11:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":null}}`,
			`{"rate_limits" broken`,
			strings.Replace(limitLine(at, 94), at.Format(time.RFC3339Nano), "no time", 1),
			// Longer than the reader's buffer: passed over, and the next line is read.
			strings.Replace(limitLine(at, 95), `"info":null`, `"info":"`+strings.Repeat("x", 3*limitLineMax)+`"`, 1),
			limitLine(at, 2),
			limitLine(historyEnd.AddDate(0, 0, -401), 96),
			limitLine(historyEnd.AddDate(0, 0, -399), 3),
		}, "\n") + "\n",
		"2026/05/02/rollout-b.jsonl": limitLine(at, 4) + "\n" + limitLine(at, 98)[:80],
		"2026/05/02/notes.txt":       limitLine(at, 99) + "\n",
		"2026/05/03/empty.jsonl":     "",
	})
	got, err := readHistory(t, always)
	if err != nil {
		t.Fatal(err)
	}
	if want := []float64{1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Errorf("readings = %v, want %v", got, want)
	}
}

// The reading is the one the live parser makes of the same line.
func TestReadLimitHistory_SameReadingAsLive(t *testing.T) {
	at := historyEnd.Add(-time.Hour)
	writeHistory(t, map[string]string{"a.jsonl": limitLine(at, 12.5) + "\n"})
	var got *tailer.RateLimitSnapshot
	if err := ReadLimitHistory(context.Background(), always, at, func(s *tailer.RateLimitSnapshot) { got = s }); err != nil {
		t.Fatal(err)
	}
	live := (&Parser{}).ParseLine(map[string]interface{}{
		"timestamp": at.Format(time.RFC3339Nano), "type": "event_msg",
		"payload": map[string]interface{}{"type": "token_count", "rate_limits": map[string]interface{}{
			"plan_type": "team",
			"primary":   map[string]interface{}{"used_percent": 12.5, "window_minutes": 10080.0, "resets_at": 1780900000.0},
		}},
	})
	if live == nil || live.RateLimit == nil || got == nil {
		t.Fatalf("live = %+v, history = %+v", live, got)
	}
	if g, w := fmt.Sprintf("%+v", *got), fmt.Sprintf("%+v", *live.RateLimit); g != w {
		t.Errorf("history gives\n%s\nlive parsing gives\n%s", g, w)
	}
}

// A model can have a limit of its own. Its readings must be told from those of
// the plan's general limits, which older records do not name.
func TestReadLimitHistory_NamesASeparateLimit(t *testing.T) {
	at := historyEnd.Add(-time.Hour)
	general := limitLine(at, 1)
	writeHistory(t, map[string]string{"a.jsonl": general + "\n" +
		strings.Replace(general, `"limit_id":"codex",`, "", 1) + "\n" +
		strings.Replace(general, `"limit_id":"codex"`, `"limit_id":"codex_other"`, 1) + "\n"})
	var got []string
	if err := ReadLimitHistory(context.Background(), always, at,
		func(s *tailer.RateLimitSnapshot) { got = append(got, s.QuotaScope+":"+s.QuotaID) }); err != nil {
		t.Fatal(err)
	}
	if want := []string{":", ":", "limit:codex_other"}; !slices.Equal(got, want) {
		t.Errorf("limits = %q, want %q", got, want)
	}
}

func TestReadLimitHistory_FileOlderThanTheRangeIsNotOpened(t *testing.T) {
	home := writeHistory(t, map[string]string{"old.jsonl": limitLine(historyEnd.Add(-time.Hour), 1) + "\n"})
	path := filepath.Join(home, "sessions", "old.jsonl")
	// Unreadable, so that opening it would be an error.
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := readHistory(t, always); err == nil {
		t.Fatal("an unreadable file in the range gave no error")
	}
	old := historyEnd.AddDate(0, 0, -401)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if got, err := readHistory(t, always); err != nil || len(got) != 0 {
		t.Errorf("readings = %v, %v, want none", got, err)
	}
}

// Consent: without it nothing is read, and a revoke stops before the next file.
func TestReadLimitHistory_NeedsThePermission(t *testing.T) {
	at := historyEnd.Add(-time.Hour)
	writeHistory(t, map[string]string{
		"a.jsonl": limitLine(at, 1) + "\n", "b.jsonl": limitLine(at, 2) + "\n", "c.jsonl": limitLine(at, 3) + "\n",
	})
	if got, err := readHistory(t, func() bool { return false }); !errors.Is(err, ErrHistoryNotGranted) || len(got) != 0 {
		t.Errorf("without the permission: %v, %v", got, err)
	}
	var found []float64
	err := ReadLimitHistory(context.Background(), func() bool { return len(found) < 2 }, at,
		func(s *tailer.RateLimitSnapshot) { found = append(found, s.Windows[0].UsedPercent) })
	if !errors.Is(err, ErrHistoryNotGranted) || len(found) != 2 {
		t.Errorf("revoked after two files: %v, %v", found, err)
	}
}

func TestReadLimitHistory_StopsWithTheDaemon(t *testing.T) {
	at := historyEnd.Add(-time.Hour)
	writeHistory(t, map[string]string{"a.jsonl": limitLine(at, 1) + "\n", "b.jsonl": limitLine(at, 2) + "\n"})
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	err := ReadLimitHistory(ctx, always, at, func(*tailer.RateLimitSnapshot) { n++; cancel() })
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Errorf("read %d files after the stop, error %v", n, err)
	}
}

func TestReadLimitHistory_SessionsFolder(t *testing.T) {
	t.Setenv(codexHomeEnvVar, t.TempDir())
	if got, err := readHistory(t, always); err != nil || len(got) != 0 {
		t.Errorf("without a sessions folder: %v, %v, want no readings and no error", got, err)
	}

	real := writeHistory(t, map[string]string{"a.jsonl": limitLine(historyEnd.Add(-time.Hour), 7) + "\n"})
	linked := t.TempDir()
	if err := os.Symlink(filepath.Join(real, "sessions"), filepath.Join(linked, "sessions")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codexHomeEnvVar, linked)
	if got, err := readHistory(t, always); err != nil || !slices.Equal(got, []float64{7}) {
		t.Errorf("with a linked sessions folder: %v, %v, want [7]", got, err)
	}

	// Without CODEX_HOME it is ~/.codex/sessions, wherever the daemon was started.
	home := t.TempDir()
	if err := os.Symlink(real, filepath.Join(home, ".codex")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(codexHomeEnvVar, "")
	if got, err := readHistory(t, always); err != nil || !slices.Equal(got, []float64{7}) {
		t.Errorf("in the default folder: %v, %v, want [7]", got, err)
	}
}
