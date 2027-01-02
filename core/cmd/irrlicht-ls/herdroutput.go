package main

import (
	"encoding/json"
	"sort"
)

// herdrOutputLimit is how long a document for a herdr plugin action may get.
// herdr 0.8.0 keeps the first 64 KB of what an action prints and drops the rest,
// which would leave half a document (#2374).
const herdrOutputLimit = 60_000

// fitted is the JSON of a document of at most limit bytes, without as few of its
// most entries as that takes. without(n) is the document without the n that
// matter least; it says itself that they are missing.
func fitted(limit, most int, without func(n int) any) ([]byte, error) {
	var failed error
	text := func(n int) []byte {
		out, err := json.MarshalIndent(without(n), "", "  ")
		if err != nil {
			failed = err
		}
		return append(out, '\n')
	}
	out := text(0)
	if len(out) > limit {
		out = text(sort.Search(most, func(n int) bool { return len(text(n)) <= limit }))
	}
	return out, failed
}
