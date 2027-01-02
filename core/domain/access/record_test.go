package access

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

func at(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

func fileCall(id string, minute int, name string) Call {
	c := Call{ID: id, Tool: "Read", At: at(minute)}
	c.AddFile(name, "/work", Read)
	return c
}

func newTestRecord() *Record {
	return NewRecord(Session{ID: "s1", Adapter: "a", Folder: "/work"}, at(100))
}

// firstRead is a transcript from its first line: a file read, a command that
// could not be read whole, a call that touches nothing and a refused one.
func firstRead() *Pass {
	command := Call{ID: "2", Tool: "Bash", At: at(2)}
	command.AddCommand("cat b; cat $X; curl https://h.example/p", "/work", "")
	refused := Call{ID: "4", Tool: "WebFetch", At: at(4)}
	refused.AddURL("https://h.example/other")
	return &Pass{
		FromStart: true, Start: at(0),
		Calls: []Call{fileCall("1", 1, "b"), command, {ID: "3", Tool: "TodoWrite", At: at(3)}, refused},
		Decisions: []Decision{
			{ID: "1", Known: true}, {ID: "2"}, {ID: "3", Known: true}, {ID: "4", Known: true, Refused: true},
		},
	}
}

func TestRecord_Counts(t *testing.T) {
	r := newTestRecord()
	if !r.Add(firstRead(), at(100)) {
		t.Fatal("Add reports no change")
	}
	if want := (CallCounts{Total: 4, Known: 2, Unknown: 1, None: 1}); r.Calls != want {
		t.Errorf("calls = %+v, want %+v", r.Calls, want)
	}
	if !r.Complete || !r.Since.Equal(at(0)) || !r.LastAt.Equal(at(4)) {
		t.Errorf("complete %v since %v last %v, want true, the transcript's start, the last call", r.Complete, r.Since, r.LastAt)
	}
	// The command's certain parts count although the rest of it is unknown.
	files, net := r.Areas[File], r.Areas[Network]
	if files.Count != 2 || files.Allowed != 1 || files.Refused != 0 || files.Sources[FromToolCall] != 1 || files.Sources[FromCommand] != 1 || files.Uses[Read] != 2 {
		t.Errorf("files = %+v", files)
	}
	if net.Count != 2 || net.Refused != 1 || net.Uses[Reach] != 2 {
		t.Errorf("network = %+v", net)
	}
	if len(r.Open) != 0 {
		t.Errorf("open calls left: %+v", r.Open)
	}
	// One file by a tool and by a command are two entries: their source says how
	// good each is.
	if len(r.Entries) != 4 {
		t.Errorf("entries = %d, want 4", len(r.Entries))
	}
}

// A daemon that starts again reads the transcript from its first line and must
// not count anything twice.
func TestRecord_ReadFromStartAgainIsTheSame(t *testing.T) {
	r := newTestRecord()
	r.Add(firstRead(), at(100))
	once := asJSON(t, r)
	r.Add(firstRead(), at(200))
	if twice := asJSON(t, r); twice != once {
		t.Errorf("read twice:\n%s\nread once:\n%s", twice, once)
	}
}

func TestRecord_LaterPassAdds(t *testing.T) {
	r := newTestRecord()
	r.Add(firstRead(), at(100))
	r.Add(&Pass{Calls: []Call{fileCall("5", 5, "b")}}, at(101))
	r.Add(&Pass{Calls: []Call{fileCall("5", 5, "b")}}, at(101)) // the same call on a second line
	r.Add(&Pass{Decisions: []Decision{{ID: "5", Known: true}, {ID: "gone", Known: true}}}, at(102))
	e := r.entry(Target{File, "/work/b", Read, FromToolCall}, false)
	if r.Calls.Total != 5 || e == nil || e.Count != 2 || e.Allowed != 2 || !e.FirstAt.Equal(at(1)) || !e.LastAt.Equal(at(5)) {
		t.Errorf("total %d, entry %+v", r.Calls.Total, e)
	}
	if r.Add(&Pass{}, at(103)) || r.Add(nil, at(103)) {
		t.Error("an empty pass reports a change")
	}
}

// An agent can go on with a session in a second transcript. What the first one
// showed stays, and a call the second one repeats is not counted again.
func TestRecord_GoesOnInAnotherFile(t *testing.T) {
	r := newTestRecord()
	first := firstRead()
	first.File = "one"
	r.Add(first, at(100))
	second := &Pass{FromStart: true, File: "two", Start: at(10), Calls: []Call{fileCall("1", 1, "b"), fileCall("9", 11, "c")}}
	r.Add(second, at(101))
	if r.Calls.Total != 5 || r.entry(Target{File, "/work/b", Read, FromToolCall}, false).Count != 1 || !r.Complete || !r.Since.Equal(at(0)) {
		t.Errorf("total %d, complete %v since %v: want the 4 calls of the first file and the new one", r.Calls.Total, r.Complete, r.Since)
	}
	// The first file is not read again, so the record does not claim it any more.
	for range 2 {
		r.Add(second, at(102))
		if r.Calls.Total != 2 || r.Complete || !r.Since.Equal(at(10)) {
			t.Errorf("read from the start again: total %d, complete %v since %v; want what the second file has", r.Calls.Total, r.Complete, r.Since)
		}
	}
}

// A session seen from the middle says so: it has no claim on what came before.
func TestRecord_FromTheMiddle(t *testing.T) {
	r := newTestRecord()
	r.Add(&Pass{Calls: []Call{fileCall("9", 120, "b")}}, at(121))
	if r.Complete || !r.Since.Equal(at(100)) {
		t.Errorf("complete %v since %v, want false and the start of the recording", r.Complete, r.Since)
	}
}

func TestRecord_Clear(t *testing.T) {
	r := newTestRecord()
	r.Add(firstRead(), at(100))
	r.Clear(at(3))
	if text := asJSON(t, r); strings.Contains(text, "h.example") || strings.Contains(text, "/work/b") || r.Calls.Total != 0 {
		t.Fatalf("still there after Clear: %s", text)
	}
	p := firstRead()
	p.Calls = append(p.Calls, Call{ID: "x", Tool: "Read"}) // no time: it may be one that was deleted
	r.Add(p, at(200))
	if r.Calls.Total != 1 || r.Complete || !r.Since.Equal(at(3)) {
		t.Errorf("after reading again: %+v complete %v since %v, want only the call after the deletion", r.Calls, r.Complete, r.Since)
	}
}

func TestRecord_DropNames(t *testing.T) {
	r := newTestRecord()
	r.Add(firstRead(), at(100))
	r.Add(&Pass{Calls: []Call{fileCall("5", 5, "secret-name")}}, at(101))
	before := r.Calls
	if !r.DropNames() || r.DropNames() {
		t.Error("DropNames must report whether there was a name")
	}
	if text := asJSON(t, r); strings.Contains(text, "secret-name") || strings.Contains(text, "h.example") {
		t.Errorf("a name is left: %s", text)
	}
	r.Add(&Pass{Decisions: []Decision{{ID: "5", Known: true}}}, at(102))
	if r.Calls != before || r.Areas[File].Count != 3 || r.Areas[File].Allowed != 2 {
		t.Errorf("counts changed: %+v, files %+v", r.Calls, r.Areas[File])
	}
}

func TestPass_WithoutNames(t *testing.T) {
	p := firstRead()
	r := newTestRecord()
	r.Add(p.WithoutNames(), at(100))
	full := newTestRecord()
	full.Add(p, at(100))
	if len(r.Entries) != 0 || r.Calls != full.Calls || !reflect.DeepEqual(r.Areas, full.Areas) {
		t.Errorf("entries %d, calls %+v, areas differ from the named record", len(r.Entries), r.Calls)
	}
	if p.Calls[0].Targets[0].Name != "/work/b" {
		t.Error("WithoutNames changed its receiver")
	}
	if (*Pass)(nil).WithoutNames() != nil {
		t.Error("nil must stay nil")
	}
}

func TestRecord_Limits(t *testing.T) {
	r := newTestRecord()
	p := &Pass{}
	for i := range MaxEntries + 50 {
		c := fileCall(fmt.Sprint(i), i, fmt.Sprintf("f%d", i))
		c.Tool = fmt.Sprintf("tool%d", i)
		p.Calls = append(p.Calls, c)
	}
	p.Calls = append(p.Calls, Call{Tool: "no tool\nbut a text", At: at(1)})
	r.Add(p, at(0))
	if len(r.Entries) != MaxEntries || len(r.Open) != maxOpen || len(r.Tools) != maxTools+1 {
		t.Errorf("entries %d, open %d, tools %d", len(r.Entries), len(r.Open), len(r.Tools))
	}
	if r.Calls.Total != MaxEntries+51 || r.Areas[File].Count != MaxEntries+50 {
		t.Errorf("total %d, files %d: what is over the limit must still be counted", r.Calls.Total, r.Areas[File].Count)
	}
	d := r.Document(Names{Asked: true})
	if d.Unnamed == nil || *d.Unnamed != 50 {
		t.Errorf("unnamed = %v, want 50", d.Unnamed)
	}
	if strings.Contains(asJSON(t, r), "but a text") {
		t.Error("a tool name that is a text was kept")
	}
}

func TestRecord_Document(t *testing.T) {
	r := newTestRecord()
	r.Add(firstRead(), at(100))

	counts := asJSON(t, r.Document(Names{}))
	for _, name := range []string{"h.example", "/work", "targets"} {
		if strings.Contains(counts, name) {
			t.Errorf("the document without names has %q: %s", name, counts)
		}
	}
	withheld := r.Document(Names{Asked: true, Withheld: "why"})
	if withheld.Targets != nil || withheld.Unnamed != nil || withheld.Unavailable["targets"] != "why" {
		t.Errorf("withheld = %+v", withheld)
	}
	full := r.Document(Names{Asked: true})
	if len(full.Targets) != 4 || full.Targets[0].Name != "h.example" || full.Targets[0].Refused != 1 || *full.Unnamed != 0 {
		t.Errorf("targets = %+v", full.Targets)
	}
	for _, a := range full.Areas {
		if a.Count != a.Allowed+a.Refused+a.NotKnown {
			t.Errorf("area %s does not add up: %+v", a.Area, a)
		}
		if a.Area == Database || a.Area == Secret {
			t.Errorf("area %s is there although nothing was seen", a.Area)
		}
	}
	if c := full.Calls; c.Total != c.Known+c.Unknown+c.None {
		t.Errorf("calls do not add up: %+v", c)
	}
}

// The id of a call and the name of a tool come from outside, so either could be a
// text. Two reads of one call still have to meet.
func TestRecord_KeepsNoTextAsIDOrTool(t *testing.T) {
	const id = "MARK mail a@b.example"
	r := newTestRecord()
	for _, c := range []Call{{ID: id, Tool: "/home/MARK/notes.txt", At: at(1)}, {ID: id, Tool: "Read", At: at(1)}, {ID: id + "2", Tool: "Read", At: at(2)}} {
		r.Add(&Pass{Calls: []Call{c}}, at(100))
	}
	if got := asJSON(t, r); strings.Contains(got, "MARK") {
		t.Fatalf("a text is kept: %s", got)
	}
	if r.Calls.Total != 2 || r.Tools["other"].Count != 1 {
		t.Errorf("calls %+v tools %s, want the repeated id to count once", r.Calls, asJSON(t, r.Tools))
	}
	var again Record
	if err := json.Unmarshal([]byte(asJSON(t, r)), &again); err != nil {
		t.Fatal(err)
	}
	if !again.Add(&Pass{Decisions: []Decision{{ID: id, Known: true}}}, at(100)) || again.Tools["other"].Allowed != 1 {
		t.Errorf("a decision does not find its call after a restart: %s", asJSON(t, again))
	}
}

// An answer is written out after the lock on the record is released, so it must
// share nothing with it: reading a map while another goroutine writes it ends the
// whole daemon.
func TestRecord_DocumentIsACopy(t *testing.T) {
	r := newTestRecord()
	r.Add(firstRead(), at(100))
	d := r.Document(Names{Asked: true})
	before := asJSON(t, d)
	r.Add(&Pass{Calls: firstRead().Calls, Decisions: firstRead().Decisions}, at(200))
	if after := asJSON(t, d); after != before {
		t.Errorf("an answer changed with the record:\n%s\n%s", after, before)
	}
}

func TestNotWatched(t *testing.T) {
	text := asJSON(t, NotWatched(Session{ID: "s", Adapter: "a"}, "why"))
	if !strings.Contains(text, `"calls":null`) || !strings.Contains(text, `"unavailable":{"calls":"why"}`) || strings.Contains(text, "since") {
		t.Errorf("not watched = %s", text)
	}
}

func TestRecord_JSONRoundTrip(t *testing.T) {
	r := newTestRecord()
	r.Add(firstRead(), at(100))
	r.Add(&Pass{Calls: []Call{fileCall("5", 5, "b")}}, at(101))
	var back Record
	if err := json.Unmarshal([]byte(asJSON(t, r)), &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*r, back) {
		t.Errorf("stored and loaded differ:\n%s\n%s", asJSON(t, r), asJSON(t, &back))
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
