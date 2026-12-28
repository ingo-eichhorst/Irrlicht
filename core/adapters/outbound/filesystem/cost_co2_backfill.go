package filesystem

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"irrlicht/core/pkg/capacity"
)

// co2BackfillMarker is written after BackfillCO2 completes successfully — not
// ".jsonl", so directory scans (here and in CostSeries/Prune) skip it. Makes
// the migration idempotent: safe to call on every daemon startup without
// rescanning already-migrated history. A failed run leaves it unwritten so
// the next startup retries.
const co2BackfillMarker = ".co2_backfilled"

// BackfillCO2 rewrites every persisted row still missing a CO2Grams estimate
// — written before issue #829 added the field — using the row's own model
// name and cumulative token counts. Without this, everyone who already had
// cost history on disk would see their CO2 History chart start flat at zero
// on the day they upgraded, instead of reflecting the activity that's
// already recorded. Runs once per data directory; see co2BackfillMarker.
func (t *CostTracker) BackfillCO2() error {
	markerPath := filepath.Join(t.dir, co2BackfillMarker)
	if _, err := os.Stat(markerPath); err == nil {
		return nil // already migrated
	}

	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return t.writeCO2BackfillMarker(markerPath)
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), costFileExt) {
			continue
		}
		project := strings.TrimSuffix(e.Name(), costFileExt)
		if err := t.backfillCO2File(filepath.Join(t.dir, e.Name()), project); err != nil {
			return err
		}
	}
	return t.writeCO2BackfillMarker(markerPath)
}

func (t *CostTracker) writeCO2BackfillMarker(path string) error {
	if err := os.MkdirAll(t.dir, 0700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(time.Now().Format(time.RFC3339)+"\n"), 0600)
}

// backfillCO2File rewrites one project's cost file in place, estimating
// CO2Grams for any row that doesn't have one yet (CO2Grams == 0 with nonzero
// cumulative tokens — a real zero-token row has nothing to estimate from and
// is left alone). Mirrors pruneFile's read-transform-atomic-rename shape.
// Unparseable lines are carried through byte-for-byte rather than dropped —
// this migration estimates a derived field, it must never lose data.
func (t *CostTracker) backfillCO2File(path, project string) error {
	t.mu.Lock()
	fm, ok := t.fileMus[project]
	if !ok {
		fm = &sync.Mutex{}
		t.fileMus[project] = fm
	}
	t.mu.Unlock()

	fm.Lock()
	defer fm.Unlock()

	in, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer in.Close()

	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), time.Now().UnixNano())
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	changed, writeErr := backfillLines(scanner, w)
	if writeErr == nil {
		writeErr = w.Flush()
	}
	closeErr := out.Close()
	if writeErr != nil || closeErr != nil {
		os.Remove(tmpPath)
		if writeErr != nil {
			return writeErr
		}
		return closeErr
	}
	if !changed {
		os.Remove(tmpPath)
		return nil
	}
	return os.Rename(tmpPath, path)
}

// processBackfillLine returns the bytes to write for one row, estimating and
// filling in CO2Grams when the row is missing one (CO2Grams == 0 with nonzero
// cumulative tokens — a real zero-token row has nothing to estimate from and
// is left alone). Malformed lines are carried through byte-for-byte, matching
// backfillCO2File's never-lose-data contract. changed reports whether the
// line was rewritten.
func processBackfillLine(line []byte) (toWrite []byte, changed bool, err error) {
	var r snapshotRow
	if err := json.Unmarshal(line, &r); err != nil {
		return line, false, nil
	}
	total := r.CumIn + r.CumOut + r.CumRead + r.CumCreate
	if r.CO2Grams != 0 || total == 0 {
		return line, false, nil
	}
	grams, _ := capacity.EstimateCO2Grams(r.Model, total)
	r.CO2Grams = grams
	marshaled, err := json.Marshal(r)
	if err != nil {
		return nil, false, err
	}
	return marshaled, true, nil
}

// backfillLines streams scanner, writing each row (backfilled via
// processBackfillLine when needed) to w, and reports whether any row was
// rewritten. Factored out of backfillCO2File so the caller's flush/close/
// rename finalization stays flat.
func backfillLines(scanner *bufio.Scanner, w *bufio.Writer) (changed bool, err error) {
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		toWrite, lineChanged, err := processBackfillLine(line)
		if err != nil {
			return changed, err
		}
		if lineChanged {
			changed = true
		}
		if _, err := w.Write(toWrite); err != nil {
			return changed, err
		}
		if err := w.WriteByte('\n'); err != nil {
			return changed, err
		}
	}
	return changed, scanner.Err()
}
