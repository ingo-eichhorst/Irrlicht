package main

import (
	"log"
	"sort"
	"sync"
	"time"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/ports/outbound"
)

// usageLimits bounds what the relay keeps of the daemons' cost logs.
type usageLimits struct {
	// rowsPerMachine and rowsPerRelay count rows. Names count too, by their
	// length (see usageRowBytes), so both bound the memory in use.
	rowsPerMachine int
	rowsPerRelay   int
	// remember is how long a machine that left is still named, and remembered
	// how many such machines there are at most.
	remember   time.Duration
	remembered int
}

func defaultUsageLimits() usageLimits {
	return usageLimits{
		rowsPerMachine: 300_000,
		rowsPerRelay:   1_000_000,
		remember:       30 * 24 * time.Hour,
		remembered:     1000,
	}
}

// usageRowBytes is the size of an outbound.UsageRow: this many bytes of names
// count as one row.
const usageRowBytes = 136

// usageStore keeps the cost logs of the connected daemons (#2385), by workspace
// and machine. It is in memory only: nothing here is written to a file, the rows
// of a connection go when it ends, and a restart forgets everything.
//
// It knows every machine that was connected, also one that sends no log, so that
// an answer can name each machine whose values are missing.
type usageStore struct {
	limits usageLimits
	now    func() time.Time

	mu         sync.Mutex
	workspaces map[string]map[string]*usageMachine // workspace → daemon_id
	size       int                                 // of all links
}

// usageMachine is one daemon in one workspace.
type usageMachine struct {
	label       string
	lastContact time.Time    // when its last connection ended
	links       []*usageLink // its live connections, the newest last
}

// usageLink is what one connection sent. A daemon that connects again while its
// old connection is still open has two; each keeps its own rows, and the newest
// answers.
type usageLink struct {
	workspace string
	daemonID  string
	tokenID   string
	announced string // Hello.UsageLog

	logs     map[string][]outbound.UsageRow
	names    map[string]string // each name once, for all rows to share
	size     int
	started  bool // the log was opened, and no part was refused since
	complete bool
	tooMuch  bool
	refused  bool // a part was refused, which is logged once
}

func newUsageStore(limits usageLimits) *usageStore {
	return &usageStore{limits: limits, now: time.Now, workspaces: map[string]map[string]*usageMachine{}}
}

// connect adds a daemon's new connection.
func (s *usageStore) connect(workspace, tokenID string, hello relay.Hello) *usageLink {
	l := &usageLink{workspace: workspace, daemonID: hello.DaemonID, tokenID: tokenID, announced: hello.UsageLog}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetLocked()
	machines := s.workspaces[workspace]
	if machines == nil {
		machines = map[string]*usageMachine{}
		s.workspaces[workspace] = machines
	}
	m := machines[hello.DaemonID]
	if m == nil {
		m = &usageMachine{}
		machines[hello.DaemonID] = m
	}
	m.label = hello.DaemonLabel
	m.links = append(m.links, l)
	return l
}

// disconnect drops the connection with its rows. The machine is remembered.
func (s *usageStore) disconnect(l *usageLink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLocked(l)
	m := s.workspaces[l.workspace][l.daemonID]
	for i, other := range m.links {
		if other == l {
			m.links = append(m.links[:i], m.links[i+1:]...)
			break
		}
	}
	m.lastContact = s.now()
	s.forgetLocked()
}

// clearLocked drops a link's rows.
func (s *usageStore) clearLocked(l *usageLink) {
	s.size -= l.size
	l.size = 0
	l.logs = map[string][]outbound.UsageRow{}
	l.names = map[string]string{}
	l.started, l.complete = false, false
}

// take adds a frame's rows to the connection's log.
//
// A frame that cannot be unpacked closes the log: its rows would be missing from
// every sum. The machine is then "loading" until the daemon opens its log again.
// So is one whose daemon sends rows without opening the log.
func (s *usageStore) take(l *usageLink, frame relay.UsageLog, decodeErr error) {
	if l.announced != relay.UsageLogShared {
		return
	}
	part, err := frame.Part()
	if decodeErr != nil {
		err = decodeErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.clearLocked(l)
		if !l.refused {
			log.Printf("relay: refused a part of a daemon's usage log, its history is not shown: %v", err)
		}
		l.refused = true
		return
	}
	if frame.Start {
		s.clearLocked(l)
		l.started, l.tooMuch = true, false
	}
	if !l.started || l.tooMuch {
		return
	}
	before := l.size
	l.add(part)
	s.size += l.size - before
	if l.size > s.limits.rowsPerMachine || s.size > s.limits.rowsPerRelay {
		log.Printf("relay: a daemon's usage log goes over the limit, its history is not shown (%d of %d, relay %d of %d)",
			l.size, s.limits.rowsPerMachine, s.size, s.limits.rowsPerRelay)
		s.clearLocked(l)
		l.tooMuch = true
		return
	}
	l.complete = l.complete || frame.Complete
}

// add appends the rows, with each name stored once.
func (l *usageLink) add(part outbound.UsageLogPart) {
	nameBytes := 0
	intern := func(name string) string {
		kept, ok := l.names[name]
		if !ok {
			kept = name
			l.names[name] = name
			nameBytes += len(name)
		}
		return kept
	}
	if len(part.Rows) == 0 {
		return
	}
	logName := intern(part.Log)
	rows := l.logs[logName]
	for _, r := range part.Rows {
		r.Project, r.Branch, r.Provider = intern(r.Project), intern(r.Branch), intern(r.Provider)
		r.Model, r.Session = intern(r.Model), intern(r.Session)
		rows = append(rows, r)
	}
	l.logs[logName] = rows
	l.size += len(part.Rows) + (nameBytes+usageRowBytes-1)/usageRowBytes
}

// state says whether the link's rows can be counted, and if not, why.
func (l *usageLink) state() string {
	switch {
	case l.announced == "":
		return history.StateTooOld
	case l.announced != relay.UsageLogShared:
		return history.StateNotShared
	case l.tooMuch:
		return history.StateTooMuch
	case !l.complete:
		return history.StateLoading
	}
	return history.StateIncluded
}

// answer calculates query for every machine of the workspace, in the order of
// their labels. revoked reports whether a token was withdrawn: the rows such a
// connection sent do not count any more, also while it is still open.
func (s *usageStore) answer(workspace string, query outbound.SeriesQuery, revoked func(tokenID string) bool) (*outbound.CostSeriesResult, []history.Machine, error) {
	buckets, err := filesystem.CostSeriesOf(query, nil)
	if err != nil {
		return nil, nil, err
	}
	found := s.list(workspace, revoked)
	machines := make([]history.Machine, 0, len(found))
	for _, f := range found {
		if f.State == history.StateIncluded {
			series, err := filesystem.CostSeriesOf(query, f.logs)
			if err != nil {
				return nil, nil, err
			}
			f.SetValues(series)
		}
		machines = append(machines, f.Machine)
	}
	return buckets, machines, nil
}

// foundMachine is a machine before its values are calculated.
type foundMachine struct {
	history.Machine
	logs map[string][]outbound.UsageRow
}

// list returns the workspace's machines. The logs in it are safe to read
// without the lock: rows are only ever added behind those that are there.
func (s *usageStore) list(workspace string, revoked func(tokenID string) bool) []foundMachine {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetLocked()
	var found []foundMachine
	for id, m := range s.workspaces[workspace] {
		f := foundMachine{Machine: history.Machine{
			DaemonID: id, DaemonLabel: m.label, State: history.StateOffline,
			Series: []history.Point{}, Totals: map[string]float64{},
		}}
		for _, l := range m.links {
			if !revoked(l.tokenID) {
				f.State = l.state()
				f.logs = l.logs
			}
		}
		if f.State == history.StateOffline {
			f.LastContact = s.now().Unix()
			if len(m.links) == 0 {
				f.LastContact = m.lastContact.Unix()
			}
		}
		if f.State == history.StateIncluded {
			logs := make(map[string][]outbound.UsageRow, len(f.logs))
			for name, rows := range f.logs {
				logs[name] = rows
			}
			f.logs = logs
		}
		found = append(found, f)
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].DaemonLabel != found[j].DaemonLabel {
			return found[i].DaemonLabel < found[j].DaemonLabel
		}
		return found[i].DaemonID < found[j].DaemonID
	})
	return found
}

// forgetLocked drops the machines that left too long ago, and the longest gone
// ones while there are too many.
func (s *usageStore) forgetLocked() {
	type gone struct {
		workspace, daemonID string
		since               time.Time
	}
	var left []gone
	for workspace, machines := range s.workspaces {
		for id, m := range machines {
			if len(m.links) == 0 {
				left = append(left, gone{workspace, id, m.lastContact})
			}
		}
	}
	sort.Slice(left, func(i, j int) bool { return left[i].since.After(left[j].since) })
	oldest := s.now().Add(-s.limits.remember)
	for i, g := range left {
		if i >= s.limits.remembered || g.since.Before(oldest) {
			delete(s.workspaces[g.workspace], g.daemonID)
			if len(s.workspaces[g.workspace]) == 0 {
				delete(s.workspaces, g.workspace)
			}
		}
	}
}
