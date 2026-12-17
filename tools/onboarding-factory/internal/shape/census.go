// Package shape takes the census of an agent's JSONL transcript format: the
// record types it writes, the key paths each record type carries, and the
// names of the tools it calls. Comparing two censuses tells a change in the
// agent's transcript FORMAT from a change in its values. A Mistral Vibe
// release renamed the tool read_file to read without a changelog line, and
// every spec still passed (#2232).
//
// The package reads; it never decides a verdict. `of shape` maps the
// comparison to an exit code and the nightly maps that to a colour.
package shape

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"irrlicht/core/application/replayengine"
)

// MaxDepth is how many object levels the key-path census descends. Deeper
// keys are tool schemas, tool arguments and nested payloads, which vary with
// what the agent did rather than with its format. Measured on b308a4684 by
// setting this value and running TestCorpus_KeysAreFormatNotData -v: depth 3
// and depth 4 report the same leave-one-out counts for every agent except
// gemini-cli (3 and 4 of 38 changed); at depth 5 that test fails, because
// mistral-vibe-v3 keys payload.session_api.sparse_history.positions by ids.
const MaxDepth = 4

// Untyped is the record type of a record that carries none of its agent's
// TypeKeys (gemini-cli's "$set" lines, muse's retained frames).
const Untyped = "(untyped)"

// Status values for a census that could not be taken.
const (
	StatusUnsupported = "unsupported"
	StatusUnreadable  = "unreadable"
)

// Error is a census that could not be taken. Status says which kind:
// unsupported (an agent the table does not describe, a transcript that is not
// JSONL) or unreadable (a missing file, an unparsable line, no records).
// Either way the caller has not looked, and must not report "no change".
type Error struct {
	Status string
	Reason string
}

func (e *Error) Error() string { return e.Status + ": " + e.Reason }

func unsupported(format string, args ...any) error {
	return &Error{Status: StatusUnsupported, Reason: fmt.Sprintf(format, args...)}
}

func unreadable(format string, args ...any) error {
	return &Error{Status: StatusUnreadable, Reason: fmt.Sprintf(format, args...)}
}

type set map[string]struct{}

func (s set) add(v string) { s[v] = struct{}{} }

// Census is the format of one transcript, or the union over several.
type Census struct {
	Transcripts int
	Records     int
	RecordTypes set
	// KeyPaths maps each record type to the key paths its records carry.
	KeyPaths  map[string]set
	ToolNames set
}

// NewCensus returns an empty census.
func NewCensus() *Census {
	return &Census{RecordTypes: set{}, KeyPaths: map[string]set{}, ToolNames: set{}}
}

// Merge adds o into c.
func (c *Census) Merge(o *Census) {
	c.Transcripts += o.Transcripts
	c.Records += o.Records
	for rt := range o.RecordTypes {
		c.RecordTypes.add(rt)
	}
	for rt, paths := range o.KeyPaths {
		dst := c.keyPaths(rt)
		for p := range paths {
			dst.add(p)
		}
	}
	for name := range o.ToolNames {
		c.ToolNames.add(name)
	}
}

func (c *Census) keyPaths(recordType string) set {
	paths, ok := c.KeyPaths[recordType]
	if !ok {
		paths = set{}
		c.KeyPaths[recordType] = paths
	}
	return paths
}

// IsJSONLTranscript reports whether path names a transcript format the census
// reads: plain or Zstandard-compressed JSONL.
func IsJSONLTranscript(path string) bool {
	return strings.HasSuffix(path, ".jsonl") || strings.HasSuffix(path, ".jsonl.zstd")
}

// Take reads the JSONL transcript at path and returns its census, read with
// agent's discriminator. It returns an *Error when the agent is not in the
// table, the file is not JSONL, a line is not a JSON object, or the
// transcript has no records at all.
func Take(path, agent string) (*Census, error) {
	d, ok := Lookup(agent)
	if !ok {
		return nil, unsupported("agent %q is not in the shape discriminator table", agent)
	}
	if !IsJSONLTranscript(path) {
		return nil, unsupported("%s is not a JSONL transcript (.jsonl or .jsonl.zstd)", path)
	}
	c := NewCensus()
	c.Transcripts = 1
	data := set{}
	for _, p := range d.DataPaths {
		data.add(p)
	}
	line := 0
	err := replayengine.ScanTranscriptLines(path, func(raw []byte) error {
		line++
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		var rec map[string]any
		if err := json.Unmarshal(raw, &rec); err != nil {
			return fmt.Errorf("line %d is not a JSON object: %v", line, err)
		}
		if rec == nil {
			return fmt.Errorf("line %d is not a JSON object: null", line)
		}
		c.add(rec, d, data)
		return nil
	})
	if err != nil {
		return nil, unreadable("%s: %v", path, err)
	}
	if c.Records == 0 {
		return nil, unreadable("%s holds no records", path)
	}
	return c, nil
}

func (c *Census) add(rec map[string]any, d Discriminator, data set) {
	c.Records++
	rt := recordType(rec, d.TypeKeys)
	c.RecordTypes.add(rt)
	walkObject(rec, "", 1, data, c.keyPaths(rt))
	for _, p := range d.ToolPaths {
		collectStrings(rec, strings.Split(p, "."), c.ToolNames)
	}
}

func recordType(rec map[string]any, keys []string) string {
	var parts []string
	for _, k := range keys {
		var v any = rec
		for _, seg := range strings.Split(k, ".") {
			obj, ok := v.(map[string]any)
			if !ok {
				v = nil
				break
			}
			v = obj[seg]
		}
		if s, ok := v.(string); ok && s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return Untyped
	}
	return strings.Join(parts, "/")
}

// walkObject records the path of every key of obj, which sits at prefix and
// at the given depth, and descends into its values, except below MaxDepth and
// below a DataPaths key.
func walkObject(obj map[string]any, prefix string, depth int, data set, out set) {
	for k, v := range obj {
		p := k
		if prefix != "" {
			p = prefix + "." + k
		}
		out.add(p)
		if _, isData := data[p]; !isData && depth < MaxDepth {
			walkValue(v, p, depth, data, out)
		}
	}
}

// walkValue descends into v, the value at path p. Array elements are
// collapsed: every element of p is visited as p+"[]".
func walkValue(v any, p string, depth int, data set, out set) {
	switch x := v.(type) {
	case map[string]any:
		walkObject(x, p, depth+1, data, out)
	case []any:
		for _, e := range x {
			walkValue(e, p+"[]", depth, data, out)
		}
	}
}

// collectStrings adds to out every non-empty string reached from v by the
// path segs.
func collectStrings(v any, segs []string, out set) {
	if len(segs) == 0 {
		if s, ok := v.(string); ok && s != "" {
			out.add(s)
		}
		return
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	key, isArray := strings.CutSuffix(segs[0], "[]")
	child := obj[key]
	if !isArray {
		collectStrings(child, segs[1:], out)
		return
	}
	elems, _ := child.([]any)
	for _, e := range elems {
		collectStrings(e, segs[1:], out)
	}
}
