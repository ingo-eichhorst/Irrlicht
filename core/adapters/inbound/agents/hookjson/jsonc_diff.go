package hookjson

import (
	"bytes"
	"reflect"
	"sort"
	"strings"
)

// --- structural diff ---

// diffValue emits the edits that turn the value at n into want. A subtree that
// already matches produces no edits at all, which is the whole mechanism by
// which comments, ordering and escaping survive: untouched bytes are never
// rewritten, so there is nothing for a serializer to get wrong.
func (s *splicer) diffValue(n *jsonNode, want interface{}, depth int, edits *[]edit) error {
	have, err := s.decodeNode(n)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(have, want) {
		return nil
	}

	switch n.kind {
	case '{':
		if m, ok := want.(map[string]interface{}); ok {
			return s.diffObject(n, m, depth, edits)
		}
	case '[':
		if a, ok := want.([]interface{}); ok {
			return s.diffArray(n, a, depth, edits)
		}
	}
	return s.replaceNode(n, want, depth, edits)
}

// replaceNode rewrites a value wholesale — a scalar that changed, or a value
// whose type changed out from under the original shape.
func (s *splicer) replaceNode(n *jsonNode, want interface{}, depth int, edits *[]edit) error {
	prefix := strings.Repeat(s.lay.indent, depth)
	if observed, ok := indentOfLine(s.blanked, n.start); ok {
		prefix = observed
	}
	text, err := encodeValue(want, prefix, s.lay)
	if err != nil {
		return err
	}
	*edits = append(*edits, edit{start: n.start, end: n.end, text: text})
	return nil
}

func (s *splicer) diffObject(n *jsonNode, want map[string]interface{}, depth int, edits *[]edit) error {
	itemIndent, closeIndent := s.containerIndents(n, depth)

	kept := make(map[string]bool, len(n.members))
	var removed []int
	for i, m := range n.members {
		value, ok := want[m.key]
		if !ok {
			removed = append(removed, i)
			continue
		}
		kept[m.key] = true
		if err := s.diffValue(m.value, value, depth+1, edits); err != nil {
			return err
		}
	}

	added := make([]string, 0, len(want))
	for k := range want {
		if !kept[k] {
			added = append(added, k)
		}
	}
	sort.Strings(added) // map iteration is random; the file must not be

	var buf bytes.Buffer
	for i, k := range added {
		if i > 0 {
			buf.WriteString("," + s.lay.newline + itemIndent)
		}
		key, err := encodeValue(k, itemIndent, s.lay)
		if err != nil {
			return err
		}
		value, err := encodeValue(want[k], itemIndent, s.lay)
		if err != nil {
			return err
		}
		buf.Write(key)
		buf.WriteString(": ")
		buf.Write(value)
	}

	return s.applyContainerEdits(n, n.itemSpans(), removed, buf.Bytes(), itemIndent, closeIndent, edits)
}

func (s *splicer) diffArray(n *jsonNode, want []interface{}, depth int, edits *[]edit) error {
	itemIndent, closeIndent := s.containerIndents(n, depth)

	have := make([]interface{}, len(n.elems))
	for i, e := range n.elems {
		v, err := s.decodeNode(e)
		if err != nil {
			return err
		}
		have[i] = v
	}

	plan, ok := alignArray(have, want)
	if !ok {
		// An insertion somewhere other than the tail has no separator we can
		// hang an edit off without guessing, and an oversized array is not
		// worth a quadratic table. Rewriting the array wholesale costs only the
		// comments inside this one array, and never corrupts — but it is still
		// a silent loss, so it is counted (fallback.go).
		countFallback(FallbackArrayRewrite)
		return s.replaceNode(n, want, depth, edits)
	}

	for _, p := range plan.paired {
		if err := s.diffValue(n.elems[p.have], want[p.want], depth+1, edits); err != nil {
			return err
		}
	}

	var buf bytes.Buffer
	for i, v := range want[plan.appendFrom:] {
		if i > 0 {
			buf.WriteString("," + s.lay.newline + itemIndent)
		}
		value, err := encodeValue(v, itemIndent, s.lay)
		if err != nil {
			return err
		}
		buf.Write(value)
	}

	return s.applyContainerEdits(n, n.itemSpans(), plan.removed, buf.Bytes(), itemIndent, closeIndent, edits)
}

// applyContainerEdits is the shared tail of diffObject and diffArray: given
// which items go away and what text gets appended, emit the edits.
func (s *splicer) applyContainerEdits(n *jsonNode, items []itemSpan, removed []int, body []byte, itemIndent, closeIndent string, edits *[]edit) error {
	// removed is always ascending, distinct and in range — diffObject appends
	// while ranging over members, alignArray appends monotonically — so "nothing
	// survives" is a count rather than a search. body is non-empty exactly when
	// something is being added, since every encoded item is at least one byte.
	if len(removed) == len(items) {
		// Nothing survives, so there is no separator to attach to: the
		// container's whole interior is rewritten instead.
		s.fillEmptyContainer(n, body, itemIndent, closeIndent, edits)
		return nil
	}

	// When the tail is being removed and new items are arriving in the same
	// pass, the new items simply take the tail's place. The comma that already
	// separates the last survivor stays exactly where it is — deleting it with
	// the tail and then re-adding it for the append means two edits at one
	// offset, which is an overlap, and anchoring the append on the removed item
	// puts the comma at an offset the deletion splices away.
	if tail := trailingRun(len(items), removed); tail >= 0 && len(body) > 0 {
		comma := s.nextComma(items[tail-1].end)
		if comma < 0 {
			return noSafeSplice(FallbackUnsupportedShape)
		}
		*edits = append(*edits, edit{
			start: s.trailerEnd(comma + 1),
			end:   items[len(items)-1].end,
			text:  []byte(s.lay.newline + itemIndent + string(body)),
		})
		earlier := removed[:len(removed)-(len(items)-tail)]
		if len(earlier) > 0 && !s.removeItems(items, earlier, edits) {
			return noSafeSplice(FallbackUnsupportedShape)
		}
		return nil
	}

	if len(removed) > 0 && !s.removeItems(items, removed, edits) {
		return noSafeSplice(FallbackUnsupportedShape)
	}
	if len(body) > 0 {
		s.appendItems(items[len(items)-1], body, itemIndent, edits)
	}
	return nil
}

// trailingRun returns the first index of the run of removed items that reaches
// the last item, or -1 when the last item survives. Callers reach it only when
// something survives, so the returned index is always >= 1.
func trailingRun(count int, removed []int) int {
	if len(removed) == 0 || removed[len(removed)-1] != count-1 {
		return -1
	}
	start := count - 1
	for k := len(removed) - 2; k >= 0 && removed[k] == start-1; k-- {
		start--
	}
	return start
}

// --- array alignment ---

type arrayPair struct{ have, want int }

type arrayPlan struct {
	paired     []arrayPair // same position, different content: recurse
	removed    []int       // indices of have that go away
	appendFrom int         // want from here on is new, all at the tail
}

// alignArray works out how have became want. It matches equal elements with a
// longest-common-subsequence, pairs up what is left position-wise so an element
// edited in place is recursed into rather than replaced (which would drop any
// comments inside it), and reports the rest as removals plus tail appends.
//
// It returns false when a new element belongs anywhere but the tail. That never
// arises from this package's own merges — hook groups are appended and removed,
// never spliced into the middle — and the caller falls back to rewriting the
// array rather than guessing at a separator.
func alignArray(have, want []interface{}) (arrayPlan, bool) {
	if len(have) > maxAlignedArray || len(want) > maxAlignedArray {
		return arrayPlan{}, false
	}

	var plan arrayPlan
	next := arrayPair{} // the first element of each side not planned yet
	for _, m := range longestCommonSubsequence(have, want) {
		plan.addGap(next, m)
		if plan.appendFrom != m.want {
			return arrayPlan{}, false // an insertion that is not at the tail
		}
		next = arrayPair{have: m.have + 1, want: m.want + 1}
	}
	plan.addGap(next, arrayPair{have: len(have), want: len(want)})
	return plan, true
}

// addGap plans the elements between two matches, from start up to but not
// including end: position-wise pairs first, then what is left of have as
// removals. What is left of want starts at appendFrom.
func (p *arrayPlan) addGap(start, end arrayPair) {
	paired := min(end.have-start.have, end.want-start.want)
	for k := 0; k < paired; k++ {
		p.paired = append(p.paired, arrayPair{have: start.have + k, want: start.want + k})
	}
	for k := start.have + paired; k < end.have; k++ {
		p.removed = append(p.removed, k)
	}
	p.appendFrom = start.want + paired
}

// maxAlignedArray bounds the quadratic alignment table below. A hook event
// array holds single-digit matcher groups, so this is far above anything a
// hand-maintained config produces — but the table costs len(a)·len(b) ints, and
// the lengths come from a file we do not control. A settings.json carrying a
// couple of megabytes of `[0,0,0,…]` would ask for tens of gigabytes and take
// the daemon down with it, so past this size the alignment is skipped and the
// array is rewritten instead: the same safe fallback a mid-array insertion
// takes, costing that array's comments and nothing else.
const maxAlignedArray = 512

// longestCommonSubsequence returns the matched index pairs of the longest run of
// deep-equal elements common to a and b, in order. Callers bound the inputs by
// maxAlignedArray, so the quadratic table is free.
func longestCommonSubsequence(a, b []interface{}) []arrayPair {
	table := make([][]int, len(a)+1)
	for i := range table {
		table[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if reflect.DeepEqual(a[i], b[j]) {
				table[i][j] = table[i+1][j+1] + 1
				continue
			}
			table[i][j] = table[i+1][j]
			if table[i][j+1] > table[i][j] {
				table[i][j] = table[i][j+1]
			}
		}
	}

	var out []arrayPair
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case reflect.DeepEqual(a[i], b[j]):
			out = append(out, arrayPair{have: i, want: j})
			i, j = i+1, j+1
		case table[i+1][j] >= table[i][j+1]:
			i++
		default:
			j++
		}
	}
	return out
}
