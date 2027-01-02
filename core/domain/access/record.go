package access

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

// RecordVersion is the form of a stored record.
const RecordVersion = 1

// The limits of one record. What is over them is still counted, without its name.
const (
	MaxEntries = 2000
	maxOpen    = 256
	maxTools   = 200
)

// Record is what one session's tool calls touched, as it is stored.
type Record struct {
	Version   int    `json:"version"`
	SessionID string `json:"session_id"`
	ParentID  string `json:"parent_session_id,omitempty"`
	Adapter   string `json:"adapter"`
	// Folder is the directory the session ran in, to delete by.
	Folder string `json:"folder,omitempty"`

	// NumbersOnly: the folder is one for which no names are kept.
	NumbersOnly bool `json:"numbers_only,omitempty"`
	// File is the name of the transcript the last calls came from. Continued says
	// that there was another one before it, and EarlierAt when the last call in
	// that one was.
	File      string    `json:"file,omitempty"`
	Continued bool      `json:"continued,omitempty"`
	EarlierAt time.Time `json:"earlier_at,omitzero"`

	// Since is the time the record covers from. Complete: that is the beginning of
	// the transcript.
	Since    time.Time `json:"since"`
	Complete bool      `json:"complete,omitempty"`
	// ClearedAt is when the user deleted what was recorded. Calls up to then are
	// not recorded again when the transcript is read from its start once more.
	ClearedAt time.Time `json:"cleared_at,omitzero"`
	LastAt    time.Time `json:"last_at,omitzero"`

	Calls   CallCounts          `json:"calls"`
	Tools   map[string]*Tally   `json:"tools,omitempty"`
	Areas   map[Area]*AreaTally `json:"areas,omitempty"`
	Entries []*Entry            `json:"entries,omitempty"`
	// Open are calls whose decision has not been seen, by the key of their id.
	Open []Call `json:"open,omitempty"`
}

// CallCounts says for how many calls it is known what they touched. The last
// three add up to Total.
type CallCounts struct {
	Total   int `json:"total"`
	Known   int `json:"known_target"`
	Unknown int `json:"unknown_target"`
	None    int `json:"no_target"`
}

// Tally counts uses of one thing and what became of them. Where the transcript
// does not say, a use is in Count only.
type Tally struct {
	Count   int       `json:"count"`
	Allowed int       `json:"allowed,omitempty"`
	Refused int       `json:"refused,omitempty"`
	LastAt  time.Time `json:"last_at,omitzero"`
}

func (t *Tally) use(at time.Time) {
	t.Count++
	if at.After(t.LastAt) {
		t.LastAt = at
	}
}

func (t *Tally) decide(refused bool) {
	if refused {
		t.Refused++
	} else {
		t.Allowed++
	}
}

// AreaTally is the tally of one area, also by use and by source.
type AreaTally struct {
	Tally
	Uses    map[Use]int    `json:"uses"`
	Sources map[Source]int `json:"sources"`
}

// Entry is one target by name.
type Entry struct {
	Target
	Tally
	FirstAt time.Time `json:"first_at,omitzero"`
}

// Session is what a record needs to know of its session.
type Session struct {
	ID, ParentID, Adapter, Folder string
}

// NewRecord starts the record of s. now is when the recording began.
func NewRecord(s Session, now time.Time) *Record {
	return &Record{Version: RecordVersion, SessionID: s.ID, ParentID: s.ParentID, Adapter: s.Adapter, Folder: s.Folder, Since: now}
}

// Add takes in what one read of the transcript showed, and reports whether that
// changed the record. now is used where the transcript has no time.
func (r *Record) Add(p *Pass, now time.Time) bool {
	if p == nil {
		return false
	}
	changed := p.File != "" && p.File != r.File
	if p.FromStart {
		if changed && r.File != "" {
			r.Continued, r.EarlierAt = true, r.LastAt
		} else {
			changed = r.restart(p) || changed
		}
	}
	if changed && p.File != "" {
		r.File = p.File
	}
	for _, c := range p.Calls {
		changed = r.call(c, now) || changed
	}
	for _, d := range p.Decisions {
		changed = r.decide(d) || changed
	}
	return changed
}

// restart empties the record before a read from the transcript's first line,
// which shows every call again. Adding those to the old counts would count them
// twice. An earlier transcript is not read again, so what it showed is gone.
func (r *Record) restart(p *Pass) bool {
	before := *r
	r.Calls, r.Tools, r.Areas, r.Entries, r.Open, r.LastAt = CallCounts{}, nil, nil, nil, nil, time.Time{}
	r.EarlierAt = time.Time{}
	if r.ClearedAt.IsZero() {
		r.Complete = !r.Continued
		if !p.Start.IsZero() {
			r.Since = p.Start
		}
	}
	return before.Calls.Total > 0 || before.Complete != r.Complete || !before.Since.Equal(r.Since)
}

func (r *Record) call(c Call, now time.Time) bool {
	// Up to done, calls were deleted or are counted already. One without a time
	// may be one of them.
	done := r.ClearedAt
	if r.EarlierAt.After(done) {
		done = r.EarlierAt
	}
	if !done.IsZero() && !c.At.After(done) {
		return false
	}
	if c.At.IsZero() {
		c.At = now
	}
	c.ID, c.Tool = callKey(c.ID), ToolName(c.Tool)
	if c.ID != "" && slices.ContainsFunc(r.Open, func(o Call) bool { return o.ID == c.ID }) {
		return false // the same call on a second line
	}
	r.Calls.Total++
	switch {
	case c.Unknown:
		r.Calls.Unknown++
	case len(c.Targets) > 0:
		r.Calls.Known++
	default:
		r.Calls.None++
	}
	if c.At.After(r.LastAt) {
		r.LastAt = c.At
	}
	r.tool(c.Tool, true).use(c.At)
	for _, t := range c.Targets {
		r.area(t.Area).add(t, c.At)
		if e := r.entry(t, true); e != nil {
			if e.FirstAt.IsZero() || c.At.Before(e.FirstAt) {
				e.FirstAt = c.At
			}
			e.use(c.At)
		}
	}
	if c.ID != "" {
		r.Open = append(r.Open, c)
		if over := len(r.Open) - maxOpen; over > 0 {
			r.Open = slices.Delete(r.Open, 0, over)
		}
	}
	return true
}

// callKey stands for the id of a call. An id comes from outside and could be any
// text, and it is stored, so a hash of it is.
func callKey(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:8])
}

func (r *Record) decide(d Decision) bool {
	key := callKey(d.ID)
	i := slices.IndexFunc(r.Open, func(c Call) bool { return c.ID == key })
	if i < 0 {
		return false
	}
	c := r.Open[i]
	r.Open = slices.Delete(r.Open, i, i+1)
	if d.Known {
		r.tool(c.Tool, false).decide(d.Refused)
		for _, t := range c.Targets {
			r.area(t.Area).decide(d.Refused)
			if e := r.entry(t, false); e != nil {
				e.decide(d.Refused)
			}
		}
	}
	return true
}

// tool returns the tally of a tool. An agent that invents names cannot fill the
// record: what is over the limit is "other".
func (r *Record) tool(name string, add bool) *Tally {
	t := r.Tools[name]
	if t == nil && len(r.Tools) >= maxTools {
		name = ToolName("")
		t = r.Tools[name]
	}
	if t == nil {
		t = &Tally{}
		if add {
			if r.Tools == nil {
				r.Tools = map[string]*Tally{}
			}
			r.Tools[name] = t
		}
	}
	return t
}

func (r *Record) area(a Area) *AreaTally {
	t := r.Areas[a]
	if t == nil {
		if r.Areas == nil {
			r.Areas = map[Area]*AreaTally{}
		}
		t = &AreaTally{Uses: map[Use]int{}, Sources: map[Source]int{}}
		r.Areas[a] = t
	}
	return t
}

func (a *AreaTally) add(t Target, at time.Time) {
	a.use(at)
	a.Uses[t.Use]++
	a.Sources[t.Source]++
}

// entry returns the entry of t, or nil when it has no name or there is no room.
func (r *Record) entry(t Target, add bool) *Entry {
	if t.Name == "" {
		return nil
	}
	for _, e := range r.Entries {
		if e.Target == t {
			return e
		}
	}
	if !add || len(r.Entries) >= MaxEntries {
		return nil
	}
	e := &Entry{Target: t}
	r.Entries = append(r.Entries, e)
	return e
}

// DropNames removes the name of every target and keeps the counts. It reports
// whether there was one.
func (r *Record) DropNames() bool {
	had := len(r.Entries) > 0
	r.Entries = nil
	for i, c := range r.Open {
		had = had || slices.ContainsFunc(c.Targets, func(t Target) bool { return t.Name != "" })
		r.Open[i] = c.withoutNames()
	}
	return had
}

// Clear deletes everything that was recorded up to now. What stays is the
// session and the time, so that the same calls are not recorded again.
func (r *Record) Clear(now time.Time) {
	*r = Record{
		Version: RecordVersion, SessionID: r.SessionID, ParentID: r.ParentID, Adapter: r.Adapter, Folder: r.Folder,
		NumbersOnly: r.NumbersOnly, File: r.File, Since: now, ClearedAt: now,
	}
}

// LastUse is when the time a record is kept for begins: at its last access, or
// without one at its own beginning.
func (r *Record) LastUse() time.Time {
	if r.LastAt.IsZero() {
		return r.Since
	}
	return r.LastAt
}

// byLast orders by the last use, the newest first, then by name.
func byLast(aAt, bAt time.Time, a, b string) int {
	return cmp.Or(bAt.Compare(aAt), cmp.Compare(a, b))
}
