package filesystem

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"irrlicht/core/ports/outbound"
)

var _ outbound.UsageLogSource = (*CostTracker)(nil)

// OpenUsageLog implements outbound.UsageLogSource.
func (t *CostTracker) OpenUsageLog() outbound.UsageLogReader {
	return &usageLogReader{dir: t.dir, read: map[string]readMark{}}
}

// errUsageLogRewritten: a log was replaced, cut short or removed since it was
// read, so the rows returned so far are not the log any more.
var errUsageLogRewritten = errors.New("the cost log was rewritten since it was read")

// readMark is how far one cost file has been read.
type readMark struct {
	offset int64
	file   os.FileInfo
}

// usageLogReader reads the cost files one after the other and remembers where
// it stopped in each. It relies on the files only growing while the daemon
// runs: Prune and BackfillCO2, which rewrite them, run once at its start
// (initCostTracker). A file that was replaced all the same is noticed by its
// identity, one that was cut short by its size.
type usageLogReader struct {
	dir     string
	read    map[string]readMark
	waiting []string // files with unread bytes, in reading order
}

// Next implements outbound.UsageLogReader.
func (r *usageLogReader) Next(max int) (outbound.UsageLogPart, error) {
	if len(r.waiting) == 0 {
		if err := r.findUnread(); err != nil {
			return outbound.UsageLogPart{}, err
		}
	}
	for len(r.waiting) > 0 {
		name := r.waiting[0]
		rows, atEnd, err := r.readRows(name, max)
		if err != nil {
			return outbound.UsageLogPart{}, err
		}
		if atEnd {
			r.waiting = r.waiting[1:]
		}
		if len(rows) > 0 {
			return outbound.UsageLogPart{Log: strings.TrimSuffix(name, costFileExt), Rows: rows}, nil
		}
	}
	return outbound.UsageLogPart{}, nil
}

// findUnread lists the files that have grown since they were read.
func (r *usageLogReader) findUnread() error {
	entries, err := os.ReadDir(r.dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	found := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), costFileExt) {
			continue
		}
		info, err := e.Info()
		if os.IsNotExist(err) {
			continue // removed since ReadDir; counted as missing below if it was read
		}
		if err != nil {
			return err
		}
		mark, known := r.read[e.Name()]
		if known {
			found++
			if !mark.stillHolds(info) {
				return errUsageLogRewritten
			}
		}
		if info.Size() > mark.offset {
			r.waiting = append(r.waiting, e.Name())
		}
	}
	if found < len(r.read) {
		return errUsageLogRewritten
	}
	return nil
}

// stillHolds reports whether the bytes before the mark are still those that
// were read, going by the file's identity and size.
func (m readMark) stillHolds(now os.FileInfo) bool {
	return os.SameFile(m.file, now) && now.Size() >= m.offset
}

// readRows reads at most max rows of one file from its mark on and moves the
// mark. atEnd means that no complete line is left. A line without its newline
// is still being written and stays for a later call. A line that is not a row
// is skipped, as scanCostFile does.
func (r *usageLogReader) readRows(name string, max int) (rows []outbound.UsageRow, atEnd bool, err error) {
	f, err := os.Open(filepath.Join(r.dir, name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, errUsageLogRewritten
		}
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	mark, known := r.read[name]
	if known && !mark.stillHolds(info) {
		return nil, false, errUsageLogRewritten
	}
	if _, err := f.Seek(mark.offset, io.SeekStart); err != nil {
		return nil, false, err
	}
	mark.file = info
	lines := bufio.NewReaderSize(f, jsonlScanBufInitial)
	for len(rows) < max {
		line, err := lines.ReadBytes('\n')
		if err == io.EOF {
			atEnd = true
			break
		}
		if err != nil {
			return nil, false, err
		}
		mark.offset += int64(len(line))
		var row snapshotRow
		if json.Unmarshal(line, &row) == nil {
			rows = append(rows, row.usageRow())
		}
	}
	r.read[name] = mark
	return rows, atEnd, nil
}

// usageRow is the part of the row that a daemon shares.
func (r snapshotRow) usageRow() outbound.UsageRow {
	return outbound.UsageRow{
		TS:        r.TS,
		Project:   r.Project,
		Branch:    r.Branch,
		Provider:  r.Provider,
		Model:     r.Model,
		Session:   r.Session,
		Cost:      r.Cost,
		CO2Grams:  r.CO2Grams,
		CumIn:     r.CumIn,
		CumOut:    r.CumOut,
		CumRead:   r.CumRead,
		CumCreate: r.CumCreate,
	}
}

// snapshotRowOf is usageRow's way back.
func snapshotRowOf(r outbound.UsageRow) snapshotRow {
	return snapshotRow{
		TS:        r.TS,
		Project:   r.Project,
		Branch:    r.Branch,
		Provider:  r.Provider,
		Model:     r.Model,
		Session:   r.Session,
		Cost:      r.Cost,
		CO2Grams:  r.CO2Grams,
		CumIn:     r.CumIn,
		CumOut:    r.CumOut,
		CumRead:   r.CumRead,
		CumCreate: r.CumCreate,
	}
}

// ErrTooManyValues is CostSeriesOf's answer to a query that is too fine for the
// number of names it is grouped by.
var ErrTooManyValues = errors.New("the series would have too many values")

// countKeys counts the names on q's group axis in the rows of its window.
func countKeys(q outbound.SeriesQuery, logs map[string][]outbound.UsageRow) int {
	keys := map[string]bool{}
	for name, rows := range logs {
		for _, r := range rows {
			if r.TS >= q.Start && r.TS < q.End {
				keys[rowKey(snapshotRowOf(r), q.Group, name)] = true
			}
		}
	}
	return len(keys)
}

// CostSeriesOf answers q from rows held in memory, keyed by the name of the log
// they came from. It is CostTracker.CostSeries with another source of rows: for
// the rows of a whole cost directory both give the same result to the last bit,
// because the logs are added up in the order os.ReadDir lists their files.
//
// Every cost is at the API token price, also with q.PlanBasis: a UsageRow has no
// subscription and no share of one, and there are no plan prices here. It has no
// labels either, so with q.Refs no row counts.
//
// It gives ErrTooManyValues when the result would have more than maxValues
// values, buckets without one included: those are allocated too.
func CostSeriesOf(q outbound.SeriesQuery, logs map[string][]outbound.UsageRow, maxValues int) (*outbound.CostSeriesResult, error) {
	if _, starts := q.Buckets(); countKeys(q, logs) > maxValues/max(len(starts), 1) {
		return nil, ErrTooManyValues
	}
	names := make([]string, 0, len(logs))
	for name := range logs {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return names[i]+costFileExt < names[j]+costFileExt })
	all := make([]costLog, 0, len(names))
	for _, name := range names {
		rows := logs[name]
		all = append(all, costLog{name: name, scan: func(perRow func(snapshotRow)) error {
			for _, row := range rows {
				perRow(snapshotRowOf(row))
			}
			return nil
		}})
	}
	return costSeries(q, all, nil)
}
