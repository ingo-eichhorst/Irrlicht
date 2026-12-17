package timeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
)

// driverStep is one line of #2223's driver-steps.jsonl. A null or missing
// ts_ms or pane decodes to zero, which the reader treats like absent.
type driverStep struct {
	TSMS      int64           `json:"ts_ms"`
	N         int             `json:"n"`
	Step      string          `json:"step"`
	Slot      json.RawMessage `json:"slot"`
	Pane      string          `json:"pane"`
	PaneError string          `json:"pane_error"`
}

// paneDirs tallies the screen lane's sources, one per panes/ directory, in the
// order they were first seen.
type paneDirs struct {
	byDir map[string]*Source
	order []string
}

func (p *paneDirs) source(pane string) *Source {
	dir := path.Dir(pane) + "/"
	if p.byDir == nil {
		p.byDir = map[string]*Source{}
	}
	if p.byDir[dir] == nil {
		p.byDir[dir] = &Source{Path: dir}
		p.order = append(p.order, dir)
	}
	return p.byDir[dir]
}

func (p *paneDirs) sources() []Source {
	out := make([]Source, 0, len(p.order))
	for _, dir := range p.order {
		out = append(out, *p.byDir[dir])
	}
	return out
}

// readStepFiles reads driver-steps.jsonl (and <adapter>/driver-steps.jsonl in
// a multi run) into two lanes: the driver lane, one entry per step; and the
// screen lane, one entry per pane snapshot a timed step names, at that step's
// time (#2223 takes the snapshot just before it writes the step's line), plus
// every snapshot under panes/ that no timed step names, as untimed. Load wraps
// it in sync.OnceValues, so the two lanes share one read.
func (b *bundle) readStepFiles() (driver, screen laneRead) {
	files, failed := b.find("driver-steps.jsonl", "*/driver-steps.jsonl")
	driver.sources = failed
	var panes paneDirs
	timed := map[string]bool{} // snapshots a timed step names
	for _, rel := range files {
		driver.sources = append(driver.sources, readSource(rel, b.eachLine, func(_ int, line []byte) lineResult {
			var st driverStep
			if json.Unmarshal(line, &st) != nil {
				return lineMalformed
			}
			if st.TSMS <= 0 {
				return lineUntimed
			}
			driver.entries = append(driver.entries, Entry{
				TS: st.TSMS, Lane: LaneDriver, Source: rel, Summary: stepPrefix(rel) + stepSummary(st),
			})
			if st.Pane != "" {
				pane := path.Join(path.Dir(rel), st.Pane)
				timed[pane] = true
				panes.source(pane).Entries++
				screen.entries = append(screen.entries, Entry{
					TS: st.TSMS, Lane: LaneScreen, Source: pane, Summary: pane + ": " + b.lastScreenLine(pane),
				})
			}
			return lineTimed
		}))
	}
	snapshots, failed := b.find("panes/*", "*/panes/*")
	for _, pane := range snapshots {
		if !timed[pane] {
			s := panes.source(pane)
			s.Untimed++
			s.UntimedFiles = append(s.UntimedFiles, pane)
		}
	}
	screen.sources = append(failed, panes.sources()...)
	return driver, screen
}

// stepPrefix names the adapter of a multi run's step file.
func stepPrefix(rel string) string {
	if dir := path.Dir(rel); dir != "." {
		return dir + ": "
	}
	return ""
}

func stepSummary(st driverStep) string {
	s := fmt.Sprintf("step %d %s", st.N, st.Step)
	if slot := strings.Trim(string(st.Slot), `"`); slot != "" && slot != "null" {
		s += ", slot " + slot
	}
	if st.PaneError != "" {
		s += ", pane_error: " + st.PaneError
	}
	return s
}

// lastScreenLine is the last non-blank line of a pane snapshot: where a
// prompt, a spinner or a dialog's last line sits.
func (b *bundle) lastScreenLine(rel string) string {
	data, err := os.ReadFile(b.abs(rel))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "(snapshot missing from bundle)"
		}
		return "(snapshot unreadable: " + err.Error() + ")"
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return "(blank screen)"
}
