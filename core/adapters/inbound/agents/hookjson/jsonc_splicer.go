package hookjson

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
)

// --- the splicer ---

// splicer carries the document being edited: the original bytes that get
// copied, the blanked copy that gets parsed, the comment mask the separator
// arithmetic consults, and the formatting to match when inserting.
type splicer struct {
	orig    []byte
	blanked []byte
	mask    []bool
	lay     layout
}

// spliceSettings rewrites original so that it decodes to want, changing as few
// bytes as it can. Everything it does not have to touch stays byte-for-byte.
// Returns errNoSafeSplice when it cannot do that with confidence.
func spliceSettings(original []byte, want map[string]interface{}) ([]byte, error) {
	blanked, mask := blankCommentsMask(original)
	root, err := parseSpans(blanked)
	if err != nil {
		return nil, err
	}

	normalized, err := normalize(want)
	if err != nil {
		return nil, err
	}

	s := &splicer{orig: original, blanked: blanked, mask: mask, lay: detectLayout(original, blanked)}
	var edits []edit
	if err := s.diffValue(root, normalized, 0, &edits); err != nil {
		return nil, err
	}

	out, ok := applyEdits(original, edits)
	if !ok {
		return nil, noSafeSplice(FallbackOverlappingEdits)
	}
	if !decodesTo(out, normalized) {
		// The edit arithmetic produced something that is not the document we
		// were asked for. Never write it: a corrupted settings.json breaks the
		// agent and every later install, whereas re-encoding merely costs the
		// comments this package exists to protect.
		//
		// Counted, and the only reason that means a defect here rather than a
		// shape we declined — see fallback.go.
		return nil, noSafeSplice(FallbackVerifyFailed)
	}
	return out, nil
}

// decodesTo reports whether spliced bytes really represent want.
func decodesTo(spliced []byte, want interface{}) bool {
	got, err := decodeBytes(blankComments(spliced))
	if err != nil {
		return false
	}
	return reflect.DeepEqual(got, want)
}

// normalize round-trips a value through the decoder so it compares like-for-like
// against values decoded out of the file: an int the merge code wrote as 5 and a
// 5 read off disk must not look like a change. UseNumber keeps integer literals
// exact rather than routing them through float64.
func normalize(v interface{}) (interface{}, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return decodeBytes(data)
}

func decodeBytes(data []byte) (interface{}, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out interface{}
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *splicer) decodeNode(n *jsonNode) (interface{}, error) {
	return decodeBytes(s.blanked[n.start:n.end])
}

// --- separator arithmetic ---
//
// Appending an item emits a comma at the end of the last surviving item's value
// and the item itself after any comment trailing that value; removing the tail
// deletes exactly those two ranges, which is what makes install-then-uninstall
// byte-identical. The comma has to go before the comment and the content after
// it — putting the comma after would bury it inside a `//` comment and produce
// a file that no longer parses.

// nextComma returns the offset of the separating comma at or after from, or -1.
// Blanked comments read as whitespace, so a comment sitting between a value and
// its comma is skipped like whitespace.
func (s *splicer) nextComma(from int) int {
	for i := from; i < len(s.blanked); i++ {
		switch s.blanked[i] {
		case ',':
			return i
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return -1
		}
	}
	return -1
}

// trailerEnd returns the offset just past any comments trailing on the same
// line as from, or from itself when there are none.
//
// A block comment is consumed whole even when it spans lines. Stopping at the
// first newline would return an offset *inside* the comment, and splicing there
// either buries the inserted member in the comment or deletes its closing `*/`
// and swallows the rest of the file.
func (s *splicer) trailerEnd(from int) int {
	last := from
	for i := from; i < len(s.orig); {
		if s.mask[i] {
			for i < len(s.orig) && s.mask[i] {
				i++
			}
			last = i
			continue
		}
		if s.orig[i] == ' ' || s.orig[i] == '\t' || s.orig[i] == '\r' {
			i++
			continue
		}
		break // a newline, or real content, ends the trailer
	}
	return last
}

// itemSpan is one member or element of a container, reduced to the two offsets
// the separator arithmetic needs.
type itemSpan struct{ start, end int }

// itemSpans reduces a container's members or elements to those offsets. An
// object's item starts at its key, an array's at the value itself; both end at
// the end of the value.
func (n *jsonNode) itemSpans() []itemSpan {
	if n.kind == '{' {
		items := make([]itemSpan, len(n.members))
		for i, m := range n.members {
			items[i] = itemSpan{start: m.keyStart, end: m.value.end}
		}
		return items
	}
	items := make([]itemSpan, len(n.elems))
	for i, e := range n.elems {
		items[i] = itemSpan{start: e.start, end: e.end}
	}
	return items
}

// removeItems emits the edits that delete idx (ascending) from a container.
// Consecutive removals are handled as one run so their spans cannot overlap.
func (s *splicer) removeItems(items []itemSpan, idx []int, edits *[]edit) bool {
	for run := 0; run < len(idx); {
		i := idx[run]
		j := i
		for run+1 < len(idx) && idx[run+1] == j+1 {
			run++
			j = idx[run]
		}
		run++
		if !s.removeRun(items, i, j, edits) {
			return false
		}
	}
	return true
}

// removeRun deletes items[i..j], leaving exactly one comma between every pair
// of survivors.
//
// Which comma goes with the run depends on what survives around it. When
// nothing survives after the run, the comma *before* it must go or the last
// survivor is left with a trailing comma. When something does survive after the
// run, that same comma is what separates the survivors on either side, so the
// comma *after* the run goes instead — taking both would leave the survivors
// unseparated, and taking neither writes `,,` into the user's file.
func (s *splicer) removeRun(items []itemSpan, i, j int, edits *[]edit) bool {
	if j == len(items)-1 && i > 0 {
		comma := s.nextComma(items[i-1].end)
		if comma < 0 {
			return false
		}
		start := s.trailerEnd(comma + 1)

		// Anything trailing the removed value goes with it. Leaving it behind
		// would splice it onto the line above, and a `/* … */` landing after a
		// `//` on that line is no longer a block comment — its closing `*/`
		// becomes stray text and the file stops parsing.
		end := s.trailerEnd(items[j].end)

		// Start from the end of the line above the run rather than from the
		// previous item's comma, so a standalone comment the user wrote between
		// the two is left where it is instead of being swallowed. In the common
		// case the two positions are the same byte, which is what keeps this the
		// exact inverse of an append.
		//
		// items[i], not items[j]: the run begins at i, and anchoring on the last
		// item of a multi-item run would delete only that one and leave the rest
		// of the run in the file.
		if _, ownLine := indentOfLine(s.blanked, items[i].start); ownLine {
			if ls := lineStart(s.blanked, items[i].start); ls > start {
				start = ls - 1
			}
		}
		*edits = append(*edits, edit{start: start, end: end})
		*edits = append(*edits, edit{start: comma, end: comma + 1})
		return true
	}

	comma := s.nextComma(items[j].end)
	if comma < 0 {
		return false
	}
	start, end := items[i].start, s.trailerEnd(comma+1)
	// When the run owns its lines outright, take the lines rather than the
	// values, so nothing is left behind but correctly indented survivors.
	if indent, ok := indentOfLine(s.blanked, start); ok {
		start -= len(indent)
		end = throughLineEnd(s.orig, end)
	}
	*edits = append(*edits, edit{start: start, end: end})
	return true
}

// appendItems emits the edits that add body after the last surviving item.
func (s *splicer) appendItems(last itemSpan, body []byte, indent string, edits *[]edit) {
	*edits = append(*edits, edit{start: last.end, end: last.end, text: []byte(",")})
	at := s.trailerEnd(last.end)
	*edits = append(*edits, edit{start: at, end: at, text: []byte(s.lay.newline + indent + string(body))})
}

// fillEmptyContainer replaces a container's whole interior, used when it has no
// surviving item to hang a separator off. Emptying it again restores `{}`.
func (s *splicer) fillEmptyContainer(n *jsonNode, body []byte, itemIndent, closeIndent string, edits *[]edit) {
	text := ""
	if len(body) > 0 {
		text = s.lay.newline + itemIndent + string(body) + s.lay.newline + closeIndent
	}
	*edits = append(*edits, edit{start: n.start + 1, end: n.end - 1, text: []byte(text)})
}

// containerIndents returns the indent for a container's items and for its
// closing bracket. Observed indentation wins over a computed one, so an
// irregularly formatted file keeps its own shape.
func (s *splicer) containerIndents(n *jsonNode, depth int) (item string, closing string) {
	closing = strings.Repeat(s.lay.indent, depth)
	if observed, ok := indentOfLine(s.blanked, n.start); ok {
		closing = observed
	}
	item = closing + s.lay.indent
	if len(n.members) > 0 {
		if observed, ok := indentOfLine(s.blanked, n.members[0].keyStart); ok {
			item = observed
		}
	} else if len(n.elems) > 0 {
		if observed, ok := indentOfLine(s.blanked, n.elems[0].start); ok {
			item = observed
		}
	}
	return item, closing
}
