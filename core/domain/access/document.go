package access

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// DocumentSchema is the version of Document.
const DocumentSchema = 1

// Document answers what sessions accessed (#2375). A session that was not watched
// says so; it never shows zero for it.
type Document struct {
	Schema    int               `json:"schema"`
	SampledAt string            `json:"sampled_at"`
	Sessions  []SessionDocument `json:"sessions"`
}

// SessionDocument is the part of one session.
type SessionDocument struct {
	SessionID string `json:"session_id"`
	ParentID  string `json:"parent_session_id,omitempty"`
	Adapter   string `json:"adapter,omitempty"`
	// Since is the time it was watched from, and Complete says that this is the
	// beginning of its transcript. Both are missing when it was not watched.
	Since    string `json:"since,omitempty"`
	Complete bool   `json:"complete"`
	LastAt   string `json:"last_at,omitempty"`

	// Calls is null when the session was not watched.
	Calls *CallCounts    `json:"calls"`
	Tools []ToolDocument `json:"tools"`
	Areas []AreaDocument `json:"areas"`
	// Targets is there only when names were asked for and may be told.
	Targets []TargetDocument `json:"targets,omitempty"`
	// Unnamed is how many of the uses counted in Areas are in no entry of Targets.
	Unnamed *int `json:"unnamed,omitempty"`
	// LeftOut is how many entries were left out to keep the document short.
	LeftOut     int               `json:"left_out,omitempty"`
	Unavailable map[string]string `json:"unavailable,omitempty"`
}

// Outcome is what became of the uses in Count. Where the transcript does not say
// it, a use is under NotKnown.
type Outcome struct {
	Count    int    `json:"count"`
	Allowed  int    `json:"allowed"`
	Refused  int    `json:"refused"`
	NotKnown int    `json:"outcome_unknown"`
	LastAt   string `json:"last_at"`
}

// ToolDocument counts the calls of one tool.
type ToolDocument struct {
	Tool string `json:"tool"`
	Outcome
	Source Source `json:"source"`
}

// AreaDocument counts the uses of the targets in one area.
type AreaDocument struct {
	Area Area `json:"area"`
	Outcome
	Uses    map[Use]int    `json:"uses"`
	Sources map[Source]int `json:"sources"`
}

// TargetDocument is one target by name.
type TargetDocument struct {
	Target
	Outcome
	FirstAt string `json:"first_at"`
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (t Tally) outcome() Outcome {
	return Outcome{t.Count, t.Allowed, t.Refused, t.Count - t.Allowed - t.Refused, stamp(t.LastAt)}
}

// Names says whether a document has the names of targets.
type Names struct {
	Asked bool
	// Withheld is why they may not be told, or "".
	Withheld string
}

// Document returns what r has to say. An area or a tool nobody used is absent,
// because the record shows only what was seen and never that nothing was. What it
// returns shares nothing with r, so r can change while it is written out.
func (r *Record) Document(names Names) SessionDocument {
	calls := r.Calls
	d := SessionDocument{
		SessionID: r.SessionID, ParentID: r.ParentID, Adapter: r.Adapter,
		Since: stamp(r.Since), Complete: r.Complete, LastAt: stamp(r.LastAt),
		Calls: &calls, Tools: []ToolDocument{}, Areas: []AreaDocument{},
	}
	for name, t := range r.Tools {
		d.Tools = append(d.Tools, ToolDocument{name, t.outcome(), FromToolCall})
	}
	slices.SortFunc(d.Tools, func(a, b ToolDocument) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Tool, b.Tool)) // the one used most comes first
	})
	uses := 0
	for _, area := range Areas() {
		if t := r.Areas[area]; t != nil {
			d.Areas = append(d.Areas, AreaDocument{area, t.outcome(), maps.Clone(t.Uses), maps.Clone(t.Sources)})
			uses += t.Count
		}
	}
	if !names.Asked {
		return d
	}
	if names.Withheld != "" {
		d.Unavailable = map[string]string{"targets": names.Withheld}
		return d
	}
	entries := slices.Clone(r.Entries)
	slices.SortFunc(entries, func(a, b *Entry) int { return byLast(a.LastAt, b.LastAt, a.Name, b.Name) })
	for _, e := range entries {
		d.Targets = append(d.Targets, TargetDocument{e.Target, e.outcome(), stamp(e.FirstAt)})
		uses -= e.Count
	}
	d.Unnamed = &uses
	return d
}

// NotWatched is the part of a session nothing was recorded for.
func NotWatched(s Session, reason string) SessionDocument {
	return SessionDocument{
		SessionID: s.ID, ParentID: s.ParentID, Adapter: s.Adapter,
		Tools: []ToolDocument{}, Areas: []AreaDocument{}, Unavailable: map[string]string{"calls": reason},
	}
}
