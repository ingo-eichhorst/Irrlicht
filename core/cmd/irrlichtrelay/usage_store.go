package main

import (
	"errors"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/ports/outbound"
)

// usageLimits bounds what the relay keeps of the daemons' cost logs.
type usageLimits struct {
	// rowsPerMachine and rowsPerRelay count rows. Names count too, by what they
	// take (see usageRowBytes), so both bound the memory in use.
	rowsPerMachine int
	rowsPerRelay   int
	// valuesPerMachine bounds the memory of one calculation: the number of
	// names it is grouped by, times the number of buckets.
	valuesPerMachine int
	// remember is how long a machine that left is still named, and remembered
	// how many such machines one workspace has at most.
	remember   time.Duration
	remembered int
}

func defaultUsageLimits() usageLimits {
	return usageLimits{
		rowsPerMachine:   300_000,
		rowsPerRelay:     1_000_000,
		valuesPerMachine: 5_000_000,
		remember:         30 * 24 * time.Hour,
		remembered:       100,
	}
}

const (
	// usageRowBytes is the size of an outbound.UsageRow: this many bytes of names
	// count as one row.
	usageRowBytes = 136
	// usageNameBytes is counted for each name besides its length. It is an
	// estimate: a full store held 462 bytes for a row with five new short names,
	// and 141 for a row without (heap after a garbage collection).
	usageNameBytes = 64
	// rememberedNameBytes bounds the id and the label of a machine that left.
	rememberedNameBytes = 256
)

// usageStore keeps the cost logs of the connected daemons (#2385), by workspace
// and machine. It is in memory only: nothing here is written to a file, the rows
// of a connection go when it ends, and a restart forgets everything.
//
// It knows every machine that was connected, also one that sends no log, so that
// an answer can name each machine whose values are missing.
type usageStore struct {
	limits usageLimits
	now    func() time.Time

	// calculating is held by the one answer that is being calculated, so that
	// many requests at once do not add up their memory.
	calculating sync.Mutex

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
	m.links = slices.DeleteFunc(m.links, func(other *usageLink) bool { return other == l })
	m.lastContact = s.now()
	if len(m.links) == 0 {
		m.label = strings.Clone(strings.ToValidUTF8(m.label[:min(len(m.label), rememberedNameBytes)], ""))
	}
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
			// The error may repeat a value from the frame, of any length.
			log.Printf("relay: refused a part of a daemon's usage log, its history is not shown: %.200s", err)
		}
		l.refused = true
		return
	}
	if frame.Start {
		s.clearLocked(l)
		l.started, l.tooMuch = true, false
	}
	if !l.started {
		return
	}
	before := l.size
	l.add(part)
	s.size += l.size - before
	if s.size > s.limits.rowsPerRelay {
		s.dropReplacedLocked(l)
	}
	if l.size > s.limits.rowsPerMachine || s.size > s.limits.rowsPerRelay {
		log.Printf("relay: a daemon's usage log goes over the limit, its history is not shown (%d of %d, relay %d of %d)",
			l.size, s.limits.rowsPerMachine, s.size, s.limits.rowsPerRelay)
		s.clearLocked(l)
		l.tooMuch = true
		return
	}
	l.complete = l.complete || frame.Complete
}

// dropReplacedLocked makes room by dropping the rows of the older connections of
// l's machine. One of them would answer only if l's token is withdrawn.
func (s *usageStore) dropReplacedLocked(l *usageLink) {
	for _, older := range s.workspaces[l.workspace][l.daemonID].links {
		if older == l {
			return
		}
		s.clearLocked(older)
		older.tooMuch = true
	}
}

// add appends the rows, with each name stored once.
func (l *usageLink) add(part outbound.UsageLogPart) {
	nameBytes := 0
	intern := func(name string) string {
		kept, ok := l.names[name]
		if !ok {
			kept = name
			l.names[name] = name
			nameBytes += len(name) + usageNameBytes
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
func (s *usageStore) answer(workspace string, query outbound.SeriesQuery, revoked func(tokenID string) bool) ([]history.Machine, error) {
	found := s.list(workspace, revoked)
	machines := make([]history.Machine, 0, len(found))
	for _, f := range found {
		if f.State == history.StateIncluded {
			if err := s.calculate(query, &f); err != nil {
				return nil, err
			}
		}
		machines = append(machines, f.Machine)
	}
	return machines, nil
}

// calculate fills in the machine's values, or the state "too_much" when the query
// has more buckets than fit for the names of this machine.
func (s *usageStore) calculate(query outbound.SeriesQuery, f *foundMachine) error {
	s.calculating.Lock()
	defer s.calculating.Unlock()
	series, err := filesystem.CostSeriesOf(query, f.logs, s.limits.valuesPerMachine)
	switch {
	case errors.Is(err, filesystem.ErrTooManyValues):
		f.State = history.StateTooMuch
	case err != nil:
		return err
	default:
		f.SetValues(series)
	}
	return nil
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
		var live *usageLink
		for _, l := range m.links {
			if !revoked(l.tokenID) {
				live = l
			}
		}
		switch {
		case live != nil:
			f.State, f.logs = live.state(), maps.Clone(live.logs)
		case len(m.links) > 0: // open, with a withdrawn token
			f.LastContact = s.now().Unix()
		default:
			f.LastContact = m.lastContact.Unix()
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

// forgetLocked drops the machines that left too long ago, and of each workspace
// the longest gone ones while there are too many.
func (s *usageStore) forgetLocked() {
	oldest := s.now().Add(-s.limits.remember)
	for workspace, machines := range s.workspaces {
		var left []string
		for id, m := range machines {
			if len(m.links) == 0 {
				left = append(left, id)
			}
		}
		slices.SortFunc(left, func(a, b string) int {
			return machines[b].lastContact.Compare(machines[a].lastContact)
		})
		kept := 0
		for _, id := range left {
			if kept < s.limits.remembered && len(id) <= rememberedNameBytes && !machines[id].lastContact.Before(oldest) {
				kept++
				continue
			}
			delete(machines, id)
		}
		if len(machines) == 0 {
			delete(s.workspaces, workspace)
		}
	}
}
