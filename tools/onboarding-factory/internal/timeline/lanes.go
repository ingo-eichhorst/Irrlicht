package timeline

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// bundle is one run bundle being read.
type bundle struct {
	root    string
	logZone *time.Location
	run     RunInfo
	// session is the run's own session id, from run-manifest.json. creditable
	// says the staged transcript can only be that session's: session.uuids
	// lists at most one id (readManifest).
	session    string
	creditable bool
	// steps reads driver-steps.jsonl once for the driver and screen lanes.
	steps func() (driver, screen laneRead)
}

// laneRead is what one lane reader produced.
type laneRead struct {
	sources []Source
	entries []Entry
}

// readLane dispatches to the lane's reader and folds what it read into the
// lane's header line.
func (b *bundle) readLane(lane Lane) (LaneReport, []Entry) {
	var lr laneRead
	var looked string
	switch lane {
	case LaneDriver:
		looked = "driver-steps.jsonl"
		lr, _ = b.steps()
	case LaneScreen:
		looked = "panes/"
		_, lr = b.steps()
	case LaneTranscript:
		looked = "replaydata/agents/*/scenarios/*/transcript.*"
		lr = b.readTranscripts()
	case LaneDaemon:
		looked = "recordings/*.jsonl"
		lr = b.readJSONL(looked, LaneDaemon, daemonEntry)
	case LaneDecision:
		looked = "recordings/trace/*.jsonl"
		lr = b.readJSONL(looked, LaneDecision, decisionEntry)
	case LaneUI:
		looked = "ui-updates.jsonl"
		lr = b.readJSONL(looked, LaneUI, uiEntry)
	case LaneLog:
		looked = "daemon.log"
		lr = b.readLog(looked)
	}
	return foldLane(lane, looked, lr), lr.entries
}

// foldLane derives a lane's status from its sources. A source none of whose
// lines parses is marked unreadable first: a file of nothing but malformed
// lines is not a healthy lane with no entries. Then the lane is present when
// it yielded any timed entry; else unreadable when a source failed; else
// untimed when a source held something with no time (an untimed line, a
// snapshot no timed step names, a format with no per-line time); else present
// with no entries when every source is empty (an irrlichd that wrote nothing
// to daemon.log, as the live check on 2026-12-17 saw); else absent.
func foldLane(lane Lane, looked string, lr laneRead) LaneReport {
	rep := LaneReport{Lane: lane, Sources: lr.sources, Entries: len(lr.entries)}
	failed, untimed := false, false
	for i := range rep.Sources {
		s := &rep.Sources[i]
		s.markUnparsed()
		failed = failed || s.Error != ""
		untimed = untimed || s.Untimed > 0 || s.wholeFileUntimed
		if s.isEmpty() {
			s.Note = "empty"
		}
	}
	switch {
	case len(lr.entries) > 0:
		rep.Status = StatusPresent
	case failed:
		rep.Status = StatusUnreadable
	case untimed:
		rep.Status = StatusUntimed
	case len(lr.sources) > 0:
		rep.Status = StatusPresent
	default:
		rep.Status = StatusAbsent
		rep.LookedFor = looked
	}
	return rep
}

// markUnparsed turns a source whose every line was malformed into an error.
func (s *Source) markUnparsed() {
	if s.Error == "" && s.Entries == 0 && s.Untimed == 0 && s.Malformed > 0 {
		s.Error = fmt.Sprintf("none of its %d lines parses", s.Malformed)
	}
}

func (s *Source) isEmpty() bool {
	return s.Error == "" && !s.wholeFileUntimed && s.Entries+s.Untimed+s.Malformed == 0
}

// find expands each pattern under the bundle root. A directory it could not
// read becomes an error source named by its pattern, and everything it could
// read is still returned: one unreadable directory must not hide the readable
// files beside it.
func (b *bundle) find(patterns ...string) (files []string, failed []Source) {
	for _, pattern := range patterns {
		found, err := b.match(pattern)
		files = append(files, found...)
		if err != nil {
			failed = append(failed, Source{Path: pattern, Error: err.Error()})
		}
	}
	return files, failed
}

// match expands a slash-separated glob under the bundle root, in sorted order,
// like filepath.Glob. Unlike filepath.Glob it reports what it could not read
// (Glob drops I/O errors, which would print an unreadable lane as absent),
// and it goes on past such a path, returning the matches it did find with the
// errors joined on one line.
func (b *bundle) match(pattern string) ([]string, error) {
	paths := []string{""}
	var errs []string
	for _, seg := range strings.Split(pattern, "/") {
		var next []string
		for _, p := range paths {
			if !strings.ContainsAny(seg, "*?[") {
				next = append(next, path.Join(p, seg))
				continue
			}
			names, err := b.readDirNames(p)
			if err != nil {
				errs = append(errs, err.Error())
			}
			next = append(next, matching(p, seg, names)...)
		}
		paths = next
	}
	var out []string
	for _, p := range paths {
		switch _, err := os.Stat(b.abs(p)); {
		case err == nil:
			out = append(out, p)
		case !errors.Is(err, fs.ErrNotExist) && !isNotDir(err):
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return out, errors.New(strings.Join(errs, "; "))
	}
	return out, nil
}

// matching joins each name that matches seg onto dir.
func matching(dir, seg string, names []string) []string {
	var out []string
	for _, name := range names {
		if ok, _ := path.Match(seg, name); ok {
			out = append(out, path.Join(dir, name))
		}
	}
	return out
}

// readDirNames lists a bundle directory; a missing path, or one that is not a
// directory, has no names. os.ReadDir follows a symlinked directory, so it is
// read like any other (TestASymlinkedDirectoryIsRead).
func (b *bundle) readDirNames(rel string) ([]string, error) {
	entries, err := os.ReadDir(b.abs(rel))
	if errors.Is(err, fs.ErrNotExist) || isNotDir(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

// isNotDir reports a path that is a file, or one of whose parents is (ENOTDIR),
// which "*/x" patterns produce for every top-level file.
func isNotDir(err error) bool { return errors.Is(err, syscall.ENOTDIR) }

func (b *bundle) abs(rel string) string { return filepath.Join(b.root, filepath.FromSlash(rel)) }

// lineScanner calls fn with every non-blank line of a bundle file and its
// 1-based physical line number.
type lineScanner func(rel string, fn func(n int, line []byte)) error

// eachLine is the lineScanner for plain bundle files. Lines of any length are
// read whole: a websocket frame can exceed bufio.Scanner's default 64 KiB
// token. (Transcripts are read by eachTranscriptLine instead.)
func (b *bundle) eachLine(rel string, fn func(n int, line []byte)) error {
	f, err := os.Open(b.abs(rel))
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			fn(n, trimmed)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// lineResult is what a line parser makes of one line.
type lineResult int

const (
	lineTimed lineResult = iota
	lineUntimed
	lineMalformed
)

// readSource reads one bundle file into its Source: line says what each line
// was, and an error reading the file is the Source's error.
func readSource(rel string, scan lineScanner, line func(n int, l []byte) lineResult) Source {
	src := Source{Path: rel}
	if err := scan(rel, func(n int, l []byte) { src.count(line(n, l)) }); err != nil {
		src.Error = err.Error()
	}
	return src
}

func (s *Source) count(res lineResult) {
	switch res {
	case lineTimed:
		s.Entries++
	case lineUntimed:
		s.Untimed++
	case lineMalformed:
		s.Malformed++
	}
}

// readJSONL reads every file matching pattern, one entry per timed line.
func (b *bundle) readJSONL(pattern string, lane Lane, parse func(line []byte) (Entry, lineResult)) laneRead {
	files, failed := b.find(pattern)
	lr := laneRead{sources: failed}
	for _, rel := range files {
		lr.sources = append(lr.sources, readSource(rel, b.eachLine, func(_ int, line []byte) lineResult {
			e, res := parse(line)
			if res == lineTimed {
				e.Lane, e.Source = lane, rel
				lr.entries = append(lr.entries, e)
			}
			return res
		}))
	}
	return lr
}
