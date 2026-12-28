package hookyaml

import (
	"bytes"
	"fmt"
	"strings"
)

// readBlock walks the lines under the block key, recording its own keys, this
// owner's region, and the extent of every block-level entry (so a
// sentinel-bearing one can be removed whole).
//
// Split the same way findBlockKey is: the region markers and the entries are
// two independent readings of one line stream, and reading them interleaved is
// what made the top-level walk hard to follow.
func (d *document) readBlock(cfg Config, src []byte) error {
	w := blockWalk{doc: d, cfg: cfg, src: src, regionStart: -1, regionStartLine: -1, openKey: -1}

	for i := d.blockKeyLine + 1; i < len(d.lines); i++ {
		l := d.lines[i]
		if l.blank || l.comment {
			if err := w.marker(i, l); err != nil {
				return err
			}
			continue
		}
		if l.indent == 0 {
			break // the next top-level key ends the block
		}
		if w.regionStart >= 0 {
			continue // inside our own region; not a user key
		}
		if err := w.contentLine(i, l); err != nil {
			return err
		}
	}
	return w.finish()
}

// blockWalk carries readBlock's cross-line state: the open region and the open
// entry.
type blockWalk struct {
	doc *document
	cfg Config
	src []byte

	regionStart, regionStartLine int
	// openKey/openEnd/openName describe the block-level entry currently being
	// read, from its key line to the last line indented under it.
	openKey, openEnd int
	openName         string
}

// marker handles a blank or comment line, opening and closing the region.
func (w *blockWalk) marker(i int, l lineSpan) error {
	switch strings.TrimSpace(l.text) {
	case BeginMarker(w.cfg.Owner):
		if w.regionStart >= 0 {
			return w.refuse(i, "a second irrlicht-managed BEGIN marker before the first was closed")
		}
		w.regionStart, w.regionStartLine = l.start, i
	case EndMarker(w.cfg.Owner):
		if w.regionStart < 0 {
			return w.refuse(i, "an irrlicht-managed END marker with no BEGIN before it")
		}
		w.doc.region = &byteRange{start: w.regionStart, end: l.end}
		w.regionStart = -1
	}
	return nil
}

// contentLine handles a non-blank line inside the block and outside the
// region: either one of the block's own keys, or a line nested under one.
func (w *blockWalk) contentLine(i int, l lineSpan) error {
	if w.doc.blockContentIndent == 0 {
		w.doc.blockContentIndent = l.indent
	}
	if l.indent != w.doc.blockContentIndent {
		if w.openKey >= 0 {
			w.openEnd = l.end // still part of the entry that key opened
		}
		return nil
	}
	w.closeOpenEntry()
	name, err := w.doc.recordBlockKey(w.cfg, i, l)
	if err != nil {
		return err
	}
	w.openKey, w.openEnd, w.openName = l.start, l.end, name
	return nil
}

func (w *blockWalk) closeOpenEntry() {
	w.doc.closeEntry(w.cfg, w.src, w.openKey, w.openEnd, w.openName)
	w.openKey, w.openEnd, w.openName = -1, -1, ""
}

// finish closes the last entry and reports a region left open.
func (w *blockWalk) finish() error {
	w.closeOpenEntry()
	if w.regionStart < 0 {
		return nil
	}
	return w.refuse(w.regionStartLine,
		"an irrlicht-managed BEGIN marker with no matching END — the region's extent is unknown, so rewriting it could delete a user's own hooks")
}

func (w *blockWalk) refuse(i int, message string) error {
	return &UnsafeConstructError{Path: w.cfg.Path, Line: i + 1, Message: message}
}

// closeEntry finishes the block-level entry that started at start, recording
// it as a stray when it carries the owner's sentinel.
func (d *document) closeEntry(cfg Config, src []byte, start, end int, name string) {
	if start < 0 || cfg.Sentinel == "" {
		return
	}
	if !bytes.Contains(src[start:end], []byte(cfg.Sentinel)) {
		return
	}
	d.strays = append(d.strays, byteRange{start: start, end: end})
	// It is ours, so it is not a user key: dropping it here is what stops
	// checkCollisions refusing an install over our own orphaned entry.
	delete(d.blockKeys, name)
}

// deleteRanges removes ranges from src, back to front so earlier offsets stay
// valid. Ranges must not overlap.
func deleteRanges(src []byte, ranges []byteRange) []byte {
	out := src
	for i := len(ranges) - 1; i >= 0; i-- {
		out = splice(out, ranges[i].start, ranges[i].end, nil)
	}
	return out
}

func (d *document) recordBlockKey(cfg Config, i int, l lineSpan) (string, error) {
	body := strings.TrimLeft(l.text, " ")
	if strings.HasPrefix(body, "- ") || body == "-" {
		return "", &UnsafeConstructError{Path: cfg.Path, Line: i + 1,
			Message: fmt.Sprintf("the %s block is a sequence, not a mapping of event names", cfg.BlockKey)}
	}
	if strings.HasPrefix(body, "<<:") {
		return "", &UnsafeConstructError{Path: cfg.Path, Line: i + 1,
			Message: "a YAML merge key inside the block — what the merged mapping contributes is not visible from this file"}
	}
	key, rest, ok := splitKey(body)
	if !ok {
		return "", &UnsafeConstructError{Path: cfg.Path, Line: i + 1,
			Message: "a line inside the block that is not a key — the block is not the plain mapping of event names this package models"}
	}
	if v := strings.TrimSpace(stripComment(rest)); v != "" {
		switch v[0] {
		case '&', '*':
			return "", &UnsafeConstructError{Path: cfg.Path, Line: i + 1,
				Message: fmt.Sprintf("event %q uses a YAML anchor or alias; the entries it resolves to are not visible from this file", key)}
		case '|', '>':
			return "", &UnsafeConstructError{Path: cfg.Path, Line: i + 1,
				Message: fmt.Sprintf("event %q carries a block scalar; the indented lines below it are text, not entries", key)}
		}
	}
	d.blockKeys[key] = i
	return key, nil
}
