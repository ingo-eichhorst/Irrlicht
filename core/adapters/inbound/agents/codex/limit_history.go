package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"irrlicht/core/pkg/tailer"
)

// ErrHistoryNotGranted ends ReadLimitHistory when the transcripts permission is
// not granted, or no longer.
var ErrHistoryNotGranted = errors.New("codex: the transcripts permission is not granted")

// limitLineMax is the longest line that is looked at. A limit record is short:
// the longest in the committed recordings has 796 bytes (the longest line of
// grep -rh '"rate_limits":{' replaydata/agents/codex --include='*.jsonl').
// A longer line holds something else, and is passed over unread.
const limitLineMax = 64 * 1024

// limitRecord is all that is decoded of a line. Nothing else a line may hold
// is kept.
type limitRecord struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type       string                 `json:"type"`
		RateLimits map[string]interface{} `json:"rate_limits"`
	} `json:"payload"`
}

// ReadLimitHistory hands found every quota reading in the session files
// (codexSessionsDir) that was taken from from on, in no order (issue #2378). It
// asks granted before each file, and stops with an error once that says no. A
// file that cannot be read is an error too: the caller reads the past once, and
// must not take a part of it for all.
func ReadLimitHistory(ctx context.Context, granted func() bool, from time.Time, found func(*tailer.RateLimitSnapshot)) error {
	if !granted() {
		return ErrHistoryNotGranted
	}
	root, err := codexSessionsDir()
	if errors.Is(err, fs.ErrNotExist) {
		return nil // Codex has not run here yet
	}
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case !granted():
			return ErrHistoryNotGranted
		case err != nil:
			return err
		case !d.Type().IsRegular() || !strings.HasSuffix(path, transcriptExt):
			return nil
		}
		if info, err := d.Info(); err != nil || info.ModTime().Before(from) {
			return ignoreGone(err)
		}
		return ignoreGone(readLimitRecords(path, func(s *tailer.RateLimitSnapshot) {
			if !time.Unix(s.SampledAt, 0).Before(from) {
				found(s)
			}
		}))
	})
}

// ignoreGone drops the error of a file that was deleted during the walk.
func ignoreGone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// readLimitRecords is not built on the tailer's readLineCapped, which copies
// every line: nearly all of them are passed over here.
func readLimitRecords(path string, found func(*tailer.RateLimitSnapshot)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, limitLineMax)
	for tooLong := false; ; {
		part, err := r.ReadSlice('\n')
		if err == nil && !tooLong {
			if s := limitReadingOf(part); s != nil {
				found(s)
			}
		}
		switch {
		case err == io.EOF: // the last line is still being written, or there is none
			return nil
		case err != nil && err != bufio.ErrBufferFull:
			return err
		}
		tooLong = err == bufio.ErrBufferFull
	}
}

// limitReadingOf returns the quota reading line holds, nil for any other line.
func limitReadingOf(line []byte) *tailer.RateLimitSnapshot {
	// In a text the quotes would be escaped, so this is a key of the record.
	if !bytes.Contains(line, []byte(`"rate_limits"`)) {
		return nil
	}
	var rec limitRecord
	if json.Unmarshal(line, &rec) != nil || rec.Timestamp.IsZero() || rec.Payload.RateLimits == nil {
		return nil
	}
	ev := tailer.ParsedEvent{Timestamp: rec.Timestamp}
	applyCodexRateLimit(rec.Type, map[string]interface{}{"payload": map[string]interface{}{
		"type": rec.Payload.Type, "rate_limits": rec.Payload.RateLimits,
	}}, &ev)
	return ev.RateLimit
}
